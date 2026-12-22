package reconcile

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// nextPageLink is the Link header that GitHub sends when r's list has another page.
func nextPageLink(r *http.Request) string {
	next := *r.URL
	q := next.Query()
	q.Set("page", strconv.Itoa(pageOf(r)+1))
	next.RawQuery = q.Encode()
	return fmt.Sprintf(`<%s>; rel="next"`, next.String())
}

func pageOf(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		return 1
	}
	return page
}

func newTestPoller(h http.Handler) *GitHubPoller {
	return &GitHubPoller{Client: &github.Client{
		APIURL:     "https://api.github.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(h)},
	}}
}

// queriesTo returns the queries of the requests that gh received for path.
func queriesTo(gh *githubtest.GitHub, path string) []url.Values {
	var out []url.Values
	for _, r := range gh.Requests() {
		if r.Path == path {
			out = append(out, r.Query)
		}
	}
	return out
}

func TestGitHubPollerNextIssue(t *testing.T) {
	// The fake rejects requests without this token.
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 10, Title: "PR disguised as issue", Labels: []string{"agent"}, IsPullRequest: true})
	gh.AddIssue(githubtest.Issue{Number: 11, Title: "Already has PR", Body: "desc 11", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 12, Title: "Actionable issue", Body: "fix the thing", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-11"})
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/issues") {
		if q.Get("labels") != "agent" {
			t.Errorf("labels = %q, want agent", q.Get("labels"))
		}
	}
	if iss == nil || iss.Number != 12 || iss.Title != "Actionable issue" {
		t.Fatalf("NextIssue() = %+v, want #12", iss)
	}

	tmpl := "Work on #{{.Issue.Number}} ({{.Issue.Title}}) in {{.Repo}} on {{.Branch}}: {{.Issue.Body}}"
	prompt, err := RenderPrompt(tmpl, PromptData{
		Agent:  "issue-worker",
		Repo:   "pdeslaur/hl-agents",
		Label:  RunLabel(iss.Number),
		Branch: BranchName(iss.Number),
		Issue:  iss,
	})
	if err != nil {
		t.Fatalf("RenderPrompt() error = %v", err)
	}
	want := "Work on #12 (Actionable issue) in pdeslaur/hl-agents on agent/issue-12: fix the thing"
	if prompt != want {
		t.Errorf("prompt = %q, want %q", prompt, want)
	}
}

func TestGitHubPollerNoActionableIssues(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl", "")
	gh.AddIssue(githubtest.Issue{Number: 5, Title: "In flight", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-5"})
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("NextIssue() = %+v, want nil", iss)
	}
}

func TestGitHubPollerAPIError(t *testing.T) {
	p := newTestPoller(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limit exceeded", http.StatusForbidden)
	}))
	_, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "", nil)
	if err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected API error, got %v", err)
	}
}

func TestGitHubPollerNotFoundErrorFormat(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			p := newTestPoller(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message":"Not Found"}`, status)
			}))
			_, err := p.NextIssue(context.Background(), "pdeslaur/missing", IssueFilter{Label: "agent"}, "", nil)
			want := fmt.Sprintf("not found on github: %d %s", status, http.StatusText(status))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("NextIssue() error = %v, want substring %q", err, want)
			}
		})
	}
}

func TestGitHubPollerExcludeLabelsAndAnyRules(t *testing.T) {
	filter := IssueFilter{
		ExcludeLabels: []string{"agent", "needs-human"},
		Any: []IssueRule{
			{Authors: []string{"pdeslaur", "octo-sts[bot]"}},
			{Label: "needs-triage"},
		},
	}
	tests := map[string]struct {
		issues     []githubtest.Issue
		wantNumber int
		wantAuthor string
	}{
		"author": {
			issues: []githubtest.Issue{
				{Number: 1, Title: "Stranger unlabeled", Author: "stranger"},
				{Number: 2, Title: "Already agent", Author: "pdeslaur", Labels: []string{"Agent"}},
				{Number: 3, Title: "Excluded even with needs-triage", Author: "stranger", Labels: []string{"needs-triage", "needs-human"}},
				{Number: 4, Title: "From octo-sts", Author: "octo-sts[bot]"},
			},
			wantNumber: 4,
			wantAuthor: "octo-sts[bot]",
		},
		"label": {
			issues: []githubtest.Issue{
				{Number: 5, Title: "Stranger unlabeled", Author: "stranger"},
				{Number: 6, Title: "Stranger vetted", Author: "stranger", Labels: []string{"Needs-Triage"}},
			},
			wantNumber: 6,
			wantAuthor: "stranger",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
			for _, issue := range tc.issues {
				gh.AddIssue(issue)
			}
			iss, err := newTestPoller(gh).NextIssue(context.Background(), "pdeslaur/hl-agents", filter, "ghs_tok", nil)
			if err != nil {
				t.Fatalf("NextIssue() error = %v", err)
			}
			if iss == nil || iss.Number != tc.wantNumber || iss.Author != tc.wantAuthor {
				t.Fatalf("NextIssue() = %+v, want #%d by %s", iss, tc.wantNumber, tc.wantAuthor)
			}
			for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/issues") {
				if q.Has("labels") {
					t.Errorf("unexpected labels query param: %q", q.Get("labels"))
				}
			}
		})
	}
}

func TestGitHubPollerSkipsBlockedAndParentIssues(t *testing.T) {
	labels := []string{"agent", "needs-polish"}
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 20, Title: "Parent with open sub-issues", Labels: labels, SubIssues: 3, CompletedSubIssues: 1})
	gh.AddIssue(githubtest.Issue{Number: 21, Title: "Blocked by open issue", Labels: labels, Blockers: 2, OpenBlockers: 1})
	gh.AddIssue(githubtest.Issue{Number: 22, Title: "Previously blocked, now clear", Labels: labels, Blockers: 2})
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 22 {
		t.Fatalf("NextIssue() = %+v, want #22", iss)
	}

	gh2 := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh2.AddIssue(githubtest.Issue{Number: 23, Title: "Parent with all sub-issues done", Labels: labels, SubIssues: 2, CompletedSubIssues: 2})
	p2 := newTestPoller(gh2)
	iss, err = p2.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 23 {
		t.Fatalf("NextIssue() = %+v, want #23", iss)
	}

	iss, err = p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "needs-polish", IncludeBlocked: true}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue(IncludeBlocked) error = %v", err)
	}
	if iss == nil || iss.Number != 20 {
		t.Fatalf("NextIssue(IncludeBlocked) = %+v, want #20", iss)
	}
}

func TestGitHubIssuesSourcePartialFailure(t *testing.T) {
	gh := githubtest.New(t, "o/good", "tok")
	gh.AddIssue(githubtest.Issue{Number: 5, Title: "t", Labels: []string{"agent"}})
	mux := http.NewServeMux()
	mux.Handle("/", gh)
	mux.HandleFunc("/repos/o/bad/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	src := &GitHubIssuesSource{Filter: IssueFilter{Label: "agent"}, Poller: newTestPoller(mux)}
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", io.ErrUnexpectedEOF
		}
		return "tok", nil
	}
	item, err := src.Next(context.Background(), []string{"o/notoken", "o/bad", "o/good"}, tokenFor, nil)
	if err != nil {
		t.Fatalf("Next() error = %v, want nil", err)
	}
	if item == nil || item.Repo != "o/good" || item.Issue.Number != 5 {
		t.Fatalf("Next() = %+v, want issue 5 in o/good", item)
	}

}

func TestGitHubIssuesSourceAllFail(t *testing.T) {
	src := &GitHubIssuesSource{
		Poller: newTestPoller(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "rate limit exceeded", http.StatusForbidden)
		})),
	}
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", io.ErrUnexpectedEOF
		}
		return "tok", nil
	}
	item, err := src.Next(context.Background(), []string{"o/notoken", "o/a"}, tokenFor, nil)
	if err == nil || item != nil {
		t.Fatalf("Next() = %+v, %v; want error", item, err)
	}
	for _, want := range []string{"mint token o/notoken", "rate limit exceeded"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestGitHubPollerSkipsIssueWithMergedPR(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 30, Title: "Open PR", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 31, Title: "Merged PR, issue still listed open", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 32, Title: "PR closed without merging", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 39, IsPullRequest: true, Branch: "agent/issue-30"})
	// GitHub lists the newest first, so the merged one comes second.
	gh.AddIssue(githubtest.Issue{
		Number: 40, IsPullRequest: true, Branch: "agent/issue-31", State: "closed",
		MergedAt: time.Date(2026, 12, 1, 19, 50, 16, 0, time.UTC),
	})
	gh.AddIssue(githubtest.Issue{Number: 41, IsPullRequest: true, Branch: "agent/issue-31", State: "closed"})
	gh.AddIssue(githubtest.Issue{Number: 42, IsPullRequest: true, Branch: "agent/issue-32", State: "closed"})
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 32 {
		t.Fatalf("NextIssue() = %+v, want #32", iss)
	}
	var closedQueries []string
	for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/pulls") {
		switch q.Get("state") {
		case "open":
		case "closed":
			closedQueries = append(closedQueries, q.Get("head"))
		default:
			t.Errorf("state = %q, want open or closed", q.Get("state"))
		}
	}
	want := []string{"pdeslaur:agent/issue-31", "pdeslaur:agent/issue-32"}
	if strings.Join(closedQueries, ",") != strings.Join(want, ",") {
		t.Errorf("closed PR queries = %v, want %v", closedQueries, want)
	}
}

func TestGitHubPollerMergedPRCheckError(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.AddIssue(githubtest.Issue{Title: "t"})
	p := newTestPoller(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") == "closed" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		gh.ServeHTTP(w, r)
	}))
	iss, err := p.NextIssue(context.Background(), "o/r", IssueFilter{}, "", nil)
	if err == nil || iss != nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("NextIssue() = %+v, %v; want error", iss, err)
	}
}

func TestGitHubPollerPaginationMatchOnSecondPage(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	// A full page of 100 items, all filtered out (excluded label, PR, blocked).
	for i := range 100 {
		switch i % 3 {
		case 0:
			gh.AddIssue(githubtest.Issue{Title: "Excluded", Labels: []string{"blocked"}})
		case 1:
			gh.AddIssue(githubtest.Issue{Title: "PR", IsPullRequest: true})
		default:
			gh.AddIssue(githubtest.Issue{Title: "Blocked", Blockers: 1, OpenBlockers: 1})
		}
	}
	gh.AddIssue(githubtest.Issue{Number: 101, Title: "First ready on page 2"})
	gh.AddIssue(githubtest.Issue{Number: 102, Title: "Second ready on page 2"})
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{
		ExcludeLabels: []string{"blocked"},
	}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 101 {
		t.Fatalf("NextIssue() = %+v, want #101 (oldest match on page 2)", iss)
	}
	var issuePages []string
	for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/issues") {
		if q.Get("sort") != "created" || q.Get("direction") != "asc" {
			t.Errorf("sort=%q direction=%q, want created/asc", q.Get("sort"), q.Get("direction"))
		}
		if q.Get("per_page") != "100" {
			t.Errorf("per_page=%q, want 100", q.Get("per_page"))
		}
		issuePages = append(issuePages, cmp.Or(q.Get("page"), "1"))
	}
	if strings.Join(issuePages, ",") != "1,2" {
		t.Errorf("issue pages fetched = %v, want [1 2]", issuePages)
	}
}

func TestGitHubPollerIssuePageLimit(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	for range 20*100 + 1 {
		gh.AddIssue(githubtest.Issue{Title: "Excluded", Labels: []string{"skip"}})
	}
	p := newTestPoller(gh)

	var logBuf bytes.Buffer
	ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&logBuf, nil)))

	iss, err := p.NextIssue(ctx, "pdeslaur/hl-agents", IssueFilter{ExcludeLabels: []string{"skip"}}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("NextIssue() = %+v, want nil", iss)
	}
	if pagesFetched := len(queriesTo(gh, "/repos/pdeslaur/hl-agents/issues")); pagesFetched != 20 {
		t.Errorf("pagesFetched = %d, want 20", pagesFetched)
	}
	if !strings.Contains(logBuf.String(), "reached issue page limit") {
		t.Errorf("expected warning in logs, got %q", logBuf.String())
	}
}

func TestGitHubPollerOpenPRPagination(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 1, Title: "Has open PR on page 2", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 2, Title: "Ready issue", Labels: []string{"agent"}})
	// GitHub lists the newest first, so the oldest is on page 2.
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-1"})
	for i := range 100 {
		gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: fmt.Sprintf("other/branch-%d", i)})
	}
	p := newTestPoller(gh)

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 2 {
		t.Fatalf("NextIssue() = %+v, want #2", iss)
	}
	var prPages []string
	for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/pulls") {
		if q.Get("state") != "closed" {
			prPages = append(prPages, cmp.Or(q.Get("page"), "1"))
		}
	}
	if strings.Join(prPages, ",") != "1,2" {
		t.Errorf("PR pages fetched = %v, want [1 2]", prPages)
	}
}

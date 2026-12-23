package githubissues

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func testClient(h http.Handler) *github.Client {
	return &github.Client{
		APIURL:     "https://api.github.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(h)},
	}
}

// nextIssue returns the issue that a Source with filter finds in repo, or nil.
func nextIssue(ctx context.Context, h http.Handler, repo string, filter Filter, token string) (*reconcile.Issue, error) {
	src := &Source{Filter: filter, Client: testClient(h)}
	tokenFor := func(context.Context, string) (string, error) { return token, nil }
	item, err := src.Next(ctx, []string{repo}, tokenFor, nil)
	if item == nil {
		return nil, err
	}
	return item.Issue, err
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

func TestNew(t *testing.T) {
	client := &github.Client{}
	src := New(&fleet.GitHubIssuesReconciler{
		Label:          "agent",
		ExcludeLabels:  []string{"needs-human"},
		Authors:        []string{"alice"},
		Any:            []fleet.GitHubIssuesRule{{Label: "ready"}, {Authors: []string{"bob"}}},
		IncludeBlocked: true,
	}, client)
	want := Filter{
		Label:          "agent",
		ExcludeLabels:  []string{"needs-human"},
		Authors:        []string{"alice"},
		Any:            []Rule{{Label: "ready"}, {Authors: []string{"bob"}}},
		IncludeBlocked: true,
	}
	if !reflect.DeepEqual(src.Filter, want) {
		t.Errorf("Filter = %+v, want %+v", src.Filter, want)
	}
	if src.Client != client {
		t.Errorf("Client = %p, want %p", src.Client, client)
	}
}

func TestSourceNext(t *testing.T) {
	// The fake rejects requests without this token.
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 10, Title: "PR disguised as issue", Labels: []string{"agent"}, IsPullRequest: true})
	gh.AddIssue(githubtest.Issue{Number: 11, Title: "Already has PR", Body: "desc 11", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 12, Title: "Actionable issue", Body: "fix the thing", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-11"})

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/issues") {
		if q.Get("labels") != "agent" {
			t.Errorf("labels = %q, want agent", q.Get("labels"))
		}
	}
	if iss == nil || iss.Number != 12 || iss.Title != "Actionable issue" {
		t.Fatalf("Next() = %+v, want #12", iss)
	}

	tmpl := "Work on #{{.Issue.Number}} ({{.Issue.Title}}) in {{.Repo}} on {{.Branch}}: {{.Issue.Body}}"
	prompt, err := reconcile.RenderPrompt(tmpl, reconcile.PromptData{
		Agent:  "issue-worker",
		Repo:   "pdeslaur/hl-agents",
		Label:  reconcile.IssueRunLabel(iss.Number),
		Branch: reconcile.IssueBranch(iss.Number),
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

func TestSourceNoActionableIssues(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl", "")
	gh.AddIssue(githubtest.Issue{Number: 5, Title: "In flight", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-5"})

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl", Filter{Label: "agent"}, "")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("Next() = %+v, want nil", iss)
	}
}

func TestSourceAPIError(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limit exceeded", http.StatusForbidden)
	})
	_, err := nextIssue(context.Background(), h, "pdeslaur/hl", Filter{Label: "agent"}, "")
	if err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected API error, got %v", err)
	}
}

func TestSourceNotFoundErrorFormat(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message":"Not Found"}`, status)
			})
			_, err := nextIssue(context.Background(), h, "pdeslaur/missing", Filter{Label: "agent"}, "")
			want := fmt.Sprintf("not found on github: %d %s", status, http.StatusText(status))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Next() error = %v, want substring %q", err, want)
			}
		})
	}
}

func TestSourceExcludeLabelsAndAnyRules(t *testing.T) {
	filter := Filter{
		ExcludeLabels: []string{"agent", "needs-human"},
		Any: []Rule{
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
			iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", filter, "ghs_tok")
			if err != nil {
				t.Fatalf("Next() error = %v", err)
			}
			if iss == nil || iss.Number != tc.wantNumber || iss.Author != tc.wantAuthor {
				t.Fatalf("Next() = %+v, want #%d by %s", iss, tc.wantNumber, tc.wantAuthor)
			}
			for _, q := range queriesTo(gh, "/repos/pdeslaur/hl-agents/issues") {
				if q.Has("labels") {
					t.Errorf("unexpected labels query param: %q", q.Get("labels"))
				}
			}
		})
	}
}

func TestSourceSkipsBlockedAndParentIssues(t *testing.T) {
	labels := []string{"agent", "needs-polish"}
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 20, Title: "Parent with open sub-issues", Labels: labels, SubIssues: 3, CompletedSubIssues: 1})
	gh.AddIssue(githubtest.Issue{Number: 21, Title: "Blocked by open issue", Labels: labels, Blockers: 2, OpenBlockers: 1})
	gh.AddIssue(githubtest.Issue{Number: 22, Title: "Previously blocked, now clear", Labels: labels, Blockers: 2})

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss == nil || iss.Number != 22 {
		t.Fatalf("Next() = %+v, want #22", iss)
	}

	gh2 := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh2.AddIssue(githubtest.Issue{Number: 23, Title: "Parent with all sub-issues done", Labels: labels, SubIssues: 2, CompletedSubIssues: 2})
	iss, err = nextIssue(context.Background(), gh2, "pdeslaur/hl-agents", Filter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss == nil || iss.Number != 23 {
		t.Fatalf("Next() = %+v, want #23", iss)
	}

	iss, err = nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{Label: "needs-polish", IncludeBlocked: true}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next(IncludeBlocked) error = %v", err)
	}
	if iss == nil || iss.Number != 20 {
		t.Fatalf("Next(IncludeBlocked) = %+v, want #20", iss)
	}
}

func TestSourcePartialFailure(t *testing.T) {
	gh := githubtest.New(t, "o/good", "tok")
	gh.AddIssue(githubtest.Issue{Number: 5, Title: "t", Labels: []string{"agent"}})
	mux := http.NewServeMux()
	mux.Handle("/", gh)
	mux.HandleFunc("/repos/o/bad/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	src := &Source{Filter: Filter{Label: "agent"}, Client: testClient(mux)}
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

func TestSourceAllFail(t *testing.T) {
	src := &Source{
		Client: testClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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

func TestSourceSkipsIssueWithMergedPR(t *testing.T) {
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

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss == nil || iss.Number != 32 {
		t.Fatalf("Next() = %+v, want #32", iss)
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

func TestSourceMergedPRCheckError(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.AddIssue(githubtest.Issue{Title: "t"})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") == "closed" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		gh.ServeHTTP(w, r)
	})
	iss, err := nextIssue(context.Background(), h, "o/r", Filter{}, "")
	if err == nil || iss != nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Next() = %+v, %v; want error", iss, err)
	}
}

func TestSourcePaginationMatchOnSecondPage(t *testing.T) {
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

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{
		ExcludeLabels: []string{"blocked"},
	}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss == nil || iss.Number != 101 {
		t.Fatalf("Next() = %+v, want #101 (oldest match on page 2)", iss)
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

func TestSourceIssuePageLimit(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	for range 20*100 + 1 {
		gh.AddIssue(githubtest.Issue{Title: "Excluded", Labels: []string{"skip"}})
	}

	var logBuf bytes.Buffer
	ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&logBuf, nil)))

	iss, err := nextIssue(ctx, gh, "pdeslaur/hl-agents", Filter{ExcludeLabels: []string{"skip"}}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("Next() = %+v, want nil", iss)
	}
	if pagesFetched := len(queriesTo(gh, "/repos/pdeslaur/hl-agents/issues")); pagesFetched != 20 {
		t.Errorf("pagesFetched = %d, want 20", pagesFetched)
	}
	if !strings.Contains(logBuf.String(), "reached issue page limit") {
		t.Errorf("expected warning in logs, got %q", logBuf.String())
	}
}

func TestSourceOpenPRPagination(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.AddIssue(githubtest.Issue{Number: 1, Title: "Has open PR on page 2", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 2, Title: "Ready issue", Labels: []string{"agent"}})
	// GitHub lists the newest first, so the oldest is on page 2.
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/issue-1"})
	for i := range 100 {
		gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: fmt.Sprintf("other/branch-%d", i)})
	}

	iss, err := nextIssue(context.Background(), gh, "pdeslaur/hl-agents", Filter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if iss == nil || iss.Number != 2 {
		t.Fatalf("Next() = %+v, want #2", iss)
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

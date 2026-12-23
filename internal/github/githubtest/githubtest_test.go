package githubtest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

// recordingTB keeps the errors that the fake reports, instead of failing the test.
type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestUnknownRequestFailsTheTest(t *testing.T) {
	tests := map[string]struct{ method, path string }{
		"path":         {http.MethodGet, "/repos/o/r/unknown"},
		"method":       {http.MethodDelete, "/repos/o/r/issues/1"},
		"repository":   {http.MethodGet, "/repos/o/other/issues"},
		"issue number": {http.MethodGet, "/repos/o/r/issues/one"},
		"issue list":   {http.MethodGet, "/repos/o/r/issues/1/events"},
		"filter":       {http.MethodGet, "/repos/o/r/issues?assignee=me"},
		"sort":         {http.MethodGet, "/repos/o/r/issues?sort=updated"},
		"pull filter":  {http.MethodGet, "/repos/o/r/pulls?base=main"},
		"pull sort":    {http.MethodGet, "/repos/o/r/pulls?sort=updated"},
		"fork's head":  {http.MethodGet, "/repos/o/r/pulls?head=fork:fix"},
		"one level":    {http.MethodGet, "/repos/o/r/git/trees/main"},
		"all checks":   {http.MethodGet, "/repos/o/r/commits/abc/check-runs?filter=all"},
		"suite filter": {http.MethodGet, "/repos/o/r/commits/abc/check-suites?app_id=1"},
		"commit sort":  {http.MethodGet, "/repos/o/r/pulls/1/commits?sort=created"},
		"GraphQL read": {http.MethodGet, "/graphql"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tb := &recordingTB{TB: t}
			gh := githubtest.New(tb, "o/r", "")
			gh.AddIssue(githubtest.Issue{Title: "one"})
			req, err := http.NewRequestWithContext(t.Context(), tc.method, "https://api.example"+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := gh.HTTPClient().Do(req)
			if err != nil {
				t.Fatalf("Do() err = %v", err)
			}
			defer resp.Body.Close()
			if len(tb.errors) != 1 || !strings.Contains(tb.errors[0], tc.method+" https://api.example"+tc.path) {
				t.Errorf("reported errors = %q, want one that names the request", tb.errors)
			}
			if resp.StatusCode != http.StatusNotImplemented {
				t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusNotImplemented)
			}
		})
	}
}

func TestUnknownGraphQLQueryFailsTheTest(t *testing.T) {
	tb := &recordingTB{TB: t}
	gh := githubtest.New(tb, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	if err := c.GraphQL(t.Context(), "", "query { viewer { login } }", nil, nil); err == nil {
		t.Error("GraphQL() err = nil, want an error")
	}
	if _, err := c.ListReviewThreads(t.Context(), "", "o/other", 1); err == nil {
		t.Error("ListReviewThreads() of another repository: err = nil, want an error")
	}
	if len(tb.errors) != 2 {
		t.Errorf("reported errors = %q, want one for each query", tb.errors)
	}
}

func TestIssues(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	for i := range 101 {
		gh.AddIssue(githubtest.Issue{Title: fmt.Sprintf("issue %d", i+1), Labels: []string{"agent"}})
	}
	gh.AddIssue(githubtest.Issue{Labels: []string{"other"}})
	gh.AddIssue(githubtest.Issue{Labels: []string{"agent"}, State: "closed"})

	newest, err := c.ListOpenIssues(t.Context(), "tok", "o/r", "agent")
	if err != nil {
		t.Fatalf("ListOpenIssues() err = %v", err)
	}
	if len(newest) != 101 || newest[0].Number != 101 || newest[100].Number != 1 {
		t.Errorf("ListOpenIssues() = %+v, want issues 101 to 1", newest)
	}
	oldest, err := c.ListOldestOpenIssues(t.Context(), "tok", "o/r", "agent")
	if err != nil {
		t.Fatalf("ListOldestOpenIssues() err = %v", err)
	}
	slices.Reverse(oldest)
	if !slices.EqualFunc(oldest, newest, func(a, b github.Issue) bool { return a.Number == b.Number }) {
		t.Errorf("ListOldestOpenIssues() isn't ListOpenIssues() in reverse")
	}

	if err := c.CloseIssue(t.Context(), "tok", "o/r", 7); err != nil {
		t.Fatalf("CloseIssue() err = %v", err)
	}
	got, err := c.GetIssue(t.Context(), "tok", "o/r", 7)
	if err != nil {
		t.Fatalf("GetIssue() err = %v", err)
	}
	if got.State != "closed" || got.ClosedAt.IsZero() || got.Title != "issue 7" {
		t.Errorf("GetIssue() = %+v, want issue 7, closed, with its time", got)
	}
	if _, err := c.GetIssue(t.Context(), "wrong", "o/r", 7); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("GetIssue() with the wrong token: err = %v, want a 401", err)
	}
}

func TestPullRequests(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	gh.AddIssue(githubtest.Issue{Title: "not a pull request"})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "fix", State: "closed", MergedAt: time.Now()})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "fix", State: "closed"})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "other", State: "closed"})
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "fix"})

	open, err := c.ListPullRequests(t.Context(), "", "o/r", github.PullRequestQuery{State: "open"})
	if err != nil || len(open) != 1 || open[0].Number != 5 || open[0].Head.Ref != "fix" {
		t.Errorf("open pull requests = %+v, %v, want #5 from fix", open, err)
	}
	closed, err := c.ListPullRequests(t.Context(), "", "o/r", github.PullRequestQuery{State: "closed", Branch: "fix"})
	if err != nil || len(closed) != 2 || closed[0].Number != 3 || closed[0].Merged || closed[1].Number != 2 || !closed[1].Merged {
		t.Errorf("closed pull requests from fix = %+v, %v, want #3, then #2 merged", closed, err)
	}

	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	gh.AddIssue(githubtest.Issue{Number: 6, IsPullRequest: true, State: "closed", ClosedAt: at})
	for number, want := range map[int]time.Time{5: {}, 6: at} {
		if got, err := c.GetPullRequest(t.Context(), "", "o/r", number); err != nil || !got.ClosedAt.Equal(want) {
			t.Errorf("GetPullRequest(%d) closed at %v, %v, want %v", number, got.ClosedAt, err, want)
		}
	}

	requests := gh.Requests()
	if len(requests) != 4 || requests[1].Path != "/repos/o/r/pulls" || requests[1].Query.Get("head") != "o:fix" {
		t.Errorf("Requests() = %+v, want two lists of pull requests, the last with head o:fix, and two pull requests", requests)
	}
	if writes := gh.Writes(); len(writes) != 0 {
		t.Errorf("Writes() = %+v, want none", writes)
	}
}

func TestWriteCheckRuns(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	number := gh.AddIssue(githubtest.Issue{
		IsPullRequest: true, HeadSHA: "abc", CheckRuns: []githubtest.CheckRun{{ID: 5, Name: "test"}},
		Files: []githubtest.File{{Path: "a.go", Patch: "@@ -1 +1 @@"}},
	})

	created, err := c.CreateCheckRun(t.Context(), "", "o/r", "abc", github.CheckRunRequest{Name: "review", Status: "in_progress"})
	if want := (github.CheckRun{ID: 6, Name: "review", App: githubtest.CheckApp, Status: "in_progress"}); err != nil || created != want {
		t.Fatalf("CreateCheckRun() = %+v, %v, want %+v", created, err, want)
	}
	if _, err := c.UpdateCheckRun(t.Context(), "", "o/r", 6, github.CheckRunRequest{
		Name: "review", Conclusion: "failure",
		Output: &github.CheckOutput{Title: "T", Summary: "S", Annotations: []github.CheckAnnotation{{Path: "a.go"}}},
	}); err != nil {
		t.Fatalf("UpdateCheckRun() err = %v", err)
	}
	want := githubtest.CheckRun{ID: 6, Name: "review", App: githubtest.CheckApp, Status: "completed", Conclusion: "failure", Title: "T", Summary: "S", Annotations: 1}
	if got := gh.Issue(number).CheckRuns; len(got) != 2 || got[1] != want {
		t.Errorf("check runs = %+v, want the second to be %+v", got, want)
	}

	if _, err := c.CreateCheckRun(t.Context(), "", "o/r", "missing", github.CheckRunRequest{Name: "review"}); err == nil || !strings.Contains(err.Error(), "422") {
		t.Errorf("CreateCheckRun() on a missing commit: err = %v, want a 422", err)
	}
	if _, err := c.UpdateCheckRun(t.Context(), "", "o/r", 7, github.CheckRunRequest{Name: "review"}); !errors.Is(err, github.ErrNotFound) {
		t.Errorf("UpdateCheckRun() of a missing check: err = %v, want ErrNotFound", err)
	}
	files, err := c.ListPullRequestFiles(t.Context(), "", "o/r", number)
	if err != nil || len(files) != 1 || files[0] != (github.PullRequestFile{Path: "a.go", Patch: "@@ -1 +1 @@"}) {
		t.Errorf("ListPullRequestFiles() = %+v, %v, want a.go", files, err)
	}
}

func TestPullRequestDetails(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	pushed := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	updated := pushed.Add(time.Hour)
	number := gh.AddIssue(githubtest.Issue{
		IsPullRequest: true, Branch: "fix", HeadSHA: "abc", Assignees: []string{"alice"}, UpdatedAt: updated,
		Mergeable: new(false), MergeableState: "dirty",
		Commits:   slices.Repeat([]githubtest.Commit{{Parents: 2, CommittedAt: pushed}}, 101),
		CheckRuns: append(slices.Repeat([]githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure", Text: "FAIL"}}, 100), githubtest.CheckRun{Name: "last", App: "ci", Status: "queued"}),
		CheckSuites: append(make([]githubtest.CheckSuite, 100),
			githubtest.CheckSuite{App: "ci", Status: "completed", Conclusion: "success", CheckRuns: 3, CreatedAt: pushed}),
	})
	fork := gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "fix", HeadRepo: "fork/r"})
	deleted := gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "fix", HeadRepoDeleted: true})

	pr, err := c.GetPullRequest(t.Context(), "", "o/r", number)
	if err != nil || pr.Head != (github.BranchRef{Ref: "fix", SHA: "abc", Repo: "o/r"}) || pr.Base.Repo != "o/r" || pr.Assignees != 1 ||
		pr.Mergeable == nil || *pr.Mergeable || pr.MergeableState != "dirty" || !pr.UpdatedAt.Equal(updated) {
		t.Errorf("GetPullRequest() = %+v, %v, want a conflict from fix on o/r with one assignee", pr, err)
	}
	for number, repo := range map[int]string{fork: "fork/r", deleted: ""} {
		pr, err := c.GetPullRequest(t.Context(), "", "o/r", number)
		if err != nil || pr.Head.Repo != repo || pr.Mergeable != nil {
			t.Errorf("GetPullRequest(%d) = %+v, %v, want head repository %q and unknown mergeability", number, pr, err, repo)
		}
	}
	own, err := c.ListPullRequests(t.Context(), "", "o/r", github.PullRequestQuery{State: "open", Branch: "fix"})
	if err != nil || len(own) != 1 || own[0].Number != number || own[0].Mergeable != nil || !own[0].UpdatedAt.Equal(updated) {
		t.Errorf("open pull requests from fix = %+v, %v, want only #%d, without mergeability", own, err, number)
	}

	commits, err := c.ListPullRequestCommits(t.Context(), "", "o/r", number)
	if err != nil || len(commits) != 101 || commits[100] != (github.Commit{Parents: 2, CommittedAt: pushed}) {
		t.Errorf("ListPullRequestCommits() = %+v, %v, want 101 merges", commits, err)
	}
	runs, err := c.ListCheckRuns(t.Context(), "", "o/r", "abc")
	if err != nil || len(runs) != 101 || runs[0].Text != "FAIL" || runs[100] != (github.CheckRun{Name: "last", App: "ci", Status: "queued"}) {
		t.Errorf("ListCheckRuns() = %+v, %v, want 100 failures, then a queued run", runs, err)
	}
	if _, err := c.ListCheckRuns(t.Context(), "", "o/r", "missing"); err == nil || !strings.Contains(err.Error(), "422") {
		t.Errorf("ListCheckRuns() of a missing commit: err = %v, want a 422", err)
	}
	suites, err := c.ListCheckSuites(t.Context(), "", "o/r", "abc")
	want := github.CheckSuite{App: "ci", Status: "completed", Conclusion: "success", CheckRuns: 3, CreatedAt: pushed}
	if err != nil || len(suites) != 101 || suites[100] != want {
		t.Errorf("ListCheckSuites() = %+v, %v, want 101 suites, the last %+v", suites, err, want)
	}
	if _, err := c.ListCheckSuites(t.Context(), "", "o/r", "missing"); err == nil || !strings.Contains(err.Error(), "422") {
		t.Errorf("ListCheckSuites() of a missing commit: err = %v, want a 422", err)
	}
}

// The client doesn't read the number of commits, so this reads GitHub's answer itself.
func TestPullRequestCountsCommits(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Commits: make([]githubtest.Commit, 6)})
	resp, err := gh.HTTPClient().Get("https://api.example/repos/o/r/pulls/1")
	if err != nil {
		t.Fatalf("Get() err = %v", err)
	}
	defer resp.Body.Close()
	var got struct{ Commits int }
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Commits != 6 {
		t.Errorf("commits = %d, %v, want 6", got.Commits, err)
	}
}

func TestReviewThreads(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	last := githubtest.ReviewThread{Resolved: true, Path: "a.go", Line: 7, Comments: append(
		make([]githubtest.ReviewComment, 20),
		githubtest.ReviewComment{Author: "alice", AuthorType: "User", AuthorAssociation: "OWNER", Body: "b", URL: "u"},
	)}
	number := gh.AddIssue(githubtest.Issue{IsPullRequest: true, ReviewThreads: append(make([]githubtest.ReviewThread, 100), last)})

	threads, err := c.ListReviewThreads(t.Context(), "", "o/r", number)
	if err != nil || len(threads) != 101 {
		t.Fatalf("ListReviewThreads() = %d threads, %v, want 101", len(threads), err)
	}
	want := github.ReviewThread{Resolved: true, Path: "a.go", Line: 7, Comments: append(
		make([]github.ReviewComment, 19),
		github.ReviewComment{Author: "alice", AuthorType: "User", AuthorAssociation: "OWNER", Body: "b", HTMLURL: "u"},
	)}
	if !reflect.DeepEqual(threads[100], want) {
		t.Errorf("last thread = %+v, want %+v", threads[100], want)
	}
	if _, err := c.ListReviewThreads(t.Context(), "", "o/r", number+1); err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Errorf("ListReviewThreads() of a missing pull request: err = %v, want one that says so", err)
	}
}

func TestTree(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	branch, err := c.GetDefaultBranch(t.Context(), "", "o/r")
	if err != nil {
		t.Fatalf("GetDefaultBranch() err = %v", err)
	}
	if _, err := c.GetBranchCommit(t.Context(), "", "o/r", branch); !errors.Is(err, github.ErrNotFound) {
		t.Errorf("GetBranchCommit() of an empty repository: err = %v, want ErrNotFound", err)
	}

	gh.Push("commit-1", githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-1"})
	gh.Push("commit-2", githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-2"})
	commit, err := c.GetBranchCommit(t.Context(), "", "o/r", branch)
	if err != nil || commit != "commit-2" {
		t.Errorf("GetBranchCommit() = %q, %v, want commit-2", commit, err)
	}
	for commit, sha := range map[string]string{"commit-1": "sha-1", "commit-2": "sha-2"} {
		got, err := c.GetTree(t.Context(), "", "o/r", commit)
		want := github.Tree{SHA: commit, Entries: []github.TreeEntry{{Path: "cmd", Type: "tree", SHA: sha}}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("GetTree(%s) = %+v, %v, want %+v", commit, got, err, want)
		}
	}
}

func TestComments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := githubtest.New(t, "o/r", "")
		c := &github.Client{HTTPClient: gh.HTTPClient()}
		number := gh.AddIssue(githubtest.Issue{})
		if _, err := c.CreateComment(t.Context(), "", "o/r", number, "first"); err != nil {
			t.Fatalf("CreateComment() err = %v", err)
		}
		time.Sleep(time.Hour)
		second, err := c.CreateComment(t.Context(), "", "o/r", number, "second")
		if err != nil {
			t.Fatalf("CreateComment() err = %v", err)
		}

		all, err := c.ListComments(t.Context(), "", "o/r", number, time.Time{})
		if err != nil || len(all) != 2 || all[0].Body != "first" {
			t.Errorf("ListComments() = %+v, %v, want first and second", all, err)
		}
		recent, err := c.ListComments(t.Context(), "", "o/r", number, second.CreatedAt)
		if err != nil || len(recent) != 1 || recent[0] != second {
			t.Errorf("ListComments() since the second = %+v, %v, want %+v", recent, err, second)
		}
		got, err := c.GetComment(t.Context(), "", "o/r", second.ID)
		if err != nil || got != second {
			t.Errorf("GetComment() = %+v, %v, want %+v", got, err, second)
		}
	})
}

func TestCommentsSinceUsesTheLastUpdate(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	since := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	old := since.Add(-time.Hour)
	number := gh.AddIssue(githubtest.Issue{IsPullRequest: true})
	gh.AddComment(number, githubtest.Comment{Body: "old", CreatedAt: old})
	gh.AddComment(number, githubtest.Comment{Body: "edited", Author: "alice", AuthorType: "User", AuthorAssociation: "OWNER", CreatedAt: old, UpdatedAt: since})

	got, err := c.ListComments(t.Context(), "", "o/r", number, since)
	want := []github.Comment{{
		ID: 2, Body: "edited", HTMLURL: "https://github.com/o/r/pull/1#issuecomment-2",
		Author: "alice", AuthorType: "User", AuthorAssociation: "OWNER", CreatedAt: old,
	}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ListComments() = %+v, %v, want %+v", got, err, want)
	}
}

func TestEditAndDeleteComment(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	number := gh.AddIssue(githubtest.Issue{})
	old := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	gh.AddComment(number, githubtest.Comment{ID: 7, Body: "first", CreatedAt: old})
	gh.AddComment(number, githubtest.Comment{ID: 8, Body: "second", CreatedAt: old})

	gh.EditComment(7, "edited")
	got, err := c.ListComments(t.Context(), "", "o/r", number, old.Add(time.Second))
	if err != nil || len(got) != 1 || got[0].Body != "edited" || !got[0].CreatedAt.Equal(old) {
		t.Errorf("ListComments() since the edit = %+v, %v, want the edited comment", got, err)
	}
	gh.DeleteComment(7)
	if _, err := c.GetComment(t.Context(), "", "o/r", 7); !errors.Is(err, github.ErrNotFound) {
		t.Errorf("GetComment() of a deleted comment: err = %v, want ErrNotFound", err)
	}
	if got := gh.Comments(number); len(got) != 1 || got[0].ID != 8 {
		t.Errorf("Comments() = %+v, want only comment 8", got)
	}
}

func TestFail(t *testing.T) {
	for _, afterEffect := range []bool{false, true} {
		t.Run(fmt.Sprintf("afterEffect=%t", afterEffect), func(t *testing.T) {
			gh := githubtest.New(t, "o/r", "")
			c := &github.Client{HTTPClient: gh.HTTPClient()}
			number := gh.AddIssue(githubtest.Issue{})
			const path = "/repos/o/r/issues/1/comments"
			gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: path, Times: 1, AfterEffect: afterEffect})
			handled := gh.Handled(http.MethodPost, path)

			if _, err := c.ListComments(t.Context(), "", "o/r", number, time.Time{}); err != nil {
				t.Errorf("ListComments() err = %v, want only posts to fail", err)
			}
			var statusErr *github.StatusError
			if _, err := c.CreateComment(t.Context(), "", "o/r", number, "one"); !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusBadGateway {
				t.Errorf("CreateComment() err = %v, want a 502", err)
			}
			want := 0
			if afterEffect {
				want = 1
			}
			if got := gh.Comments(number); len(got) != want {
				t.Errorf("comments after the failure = %+v, want %d", got, want)
			}
			select {
			case <-handled:
				t.Error("Handled() closed after a failed request")
			default:
			}

			if _, err := c.CreateComment(t.Context(), "", "o/r", number, "two"); err != nil {
				t.Errorf("CreateComment() after the failure: err = %v", err)
			}
			select {
			case <-handled:
			default:
				t.Error("Handled() still open after a request that succeeded")
			}
			if got := len(gh.Writes()); got != 2 {
				t.Errorf("writes = %d, want 2 with the failed one", got)
			}
		})
	}
}

func TestRequestToken(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	number := gh.AddIssue(githubtest.Issue{})
	for _, token := range []string{"tok-1", ""} {
		if _, err := c.GetIssue(t.Context(), token, "o/r", number); err != nil {
			t.Fatalf("GetIssue() err = %v", err)
		}
	}
	if got := gh.Requests(); len(got) != 2 || got[0].Token != "tok-1" || got[1].Token != "" {
		t.Errorf("Requests() = %+v, want one with tok-1 and one without a token", got)
	}
}

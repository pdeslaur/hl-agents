package githubprs

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

func TestResolveGivesItemOfNext(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	pr := conflictedPR(7)
	pr.Title, pr.Body, pr.Author, pr.Labels = "Fix it", "body", "alice", []string{"autofix"}
	pr.CheckRuns = []githubtest.CheckRun{completedRun("test", "failure")}
	gh.AddIssue(pr)
	src := &Source{Filter: Filter{MaxCommits: 5, IncludeCI: true, IncludeConflicts: true}, Client: testClient(gh)}

	want, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil || want == nil {
		t.Fatalf("Next() = %+v, %v, want pull request 7", want, err)
	}
	before := len(queriesTo(gh, "/repos/o/r/pulls/7"))
	got, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "O/R/pr-7")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Resolve() = %+v, want %+v as from Next", got, want)
	}
	if n := len(queriesTo(gh, "/repos/o/r/pulls/7")) - before; n != 1 {
		t.Errorf("Resolve() read the pull request %d times, want once", n)
	}
}

func TestResolveNothingToDo(t *testing.T) {
	filter := Filter{
		PRSelector:       reconcile.PRSelector{BranchPrefix: "agent/", ExcludeLabels: []string{"needs-human"}, SkipAssigned: true},
		MaxCommits:       2,
		IncludeCI:        true,
		IncludeConflicts: true,
	}
	tests := []struct {
		name   string
		change func(*githubtest.Issue)
		want   bool
	}{
		{name: "still needs work", change: func(*githubtest.Issue) {}, want: true},
		{name: "closed without a merge", change: func(pr *githubtest.Issue) { pr.State, pr.ClosedAt = "closed", time.Now() }},
		{name: "merged", change: func(pr *githubtest.Issue) {
			pr.State, pr.ClosedAt, pr.MergedAt = "closed", time.Now(), time.Now()
		}},
		{name: "from a fork", change: func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" }},
		{name: "another branch", change: func(pr *githubtest.Issue) { pr.Branch = "feature" }},
		{name: "excluded label", change: func(pr *githubtest.Issue) { pr.Labels = []string{"needs-human"} }},
		{name: "assigned", change: func(pr *githubtest.Issue) { pr.Assignees = []string{"alice"} }},
		{name: "green checks", change: func(pr *githubtest.Issue) {
			pr.CheckRuns = []githubtest.CheckRun{completedRun("test", "success")}
		}},
		{name: "running checks", change: func(pr *githubtest.Issue) {
			pr.CheckRuns = append(pr.CheckRuns, githubtest.CheckRun{Name: "lint", Status: "in_progress"})
		}},
		{name: "too many commits", change: func(pr *githubtest.Issue) { pr.Commits = append(pr.Commits, pr.Commits...) }},
		{name: "an issue", change: func(pr *githubtest.Issue) { pr.IsPullRequest = false }},
		{name: "another number", change: func(pr *githubtest.Issue) { pr.Number = 8 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := githubtest.New(t, "o/r", "")
			pr := cleanPR(7)
			pr.CheckRuns = []githubtest.CheckRun{completedRun("test", "failure")}
			tt.change(&pr)
			gh.AddIssue(pr)
			src := &Source{Filter: filter, Client: testClient(gh)}
			item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "o/r/pr-7")
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if got := item != nil; got != tt.want {
				t.Errorf("Resolve() = %+v, want an item: %t", item, tt.want)
			}
		})
	}
}

func TestResolveUnknownMergeabilityIsNotReady(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	pr := cleanPR(7)
	pr.Mergeable, pr.MergeableState = nil, "unknown"
	gh.AddIssue(pr)
	src := &Source{Filter: Filter{MaxCommits: 5, IncludeCI: true}, Client: testClient(gh)}
	if item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "o/r/pr-7"); item != nil || !errors.Is(err, reconcile.ErrNotReady) {
		t.Errorf("Resolve() = %+v, %v, want ErrNotReady", item, err)
	}
}

func TestNextPassesOverUnknownMergeability(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	unknown := cleanPR(7)
	unknown.Mergeable, unknown.MergeableState = nil, "unknown"
	gh.AddIssue(unknown)
	gh.AddIssue(conflictedPR(8))
	pr, _, err := nextPR(gh, Filter{MaxCommits: 5, IncludeConflicts: true}, "")
	if err != nil || pr == nil || pr.Number != 8 {
		t.Errorf("Next() = %+v, %v, want #8", pr, err)
	}
}

func TestResolveErrors(t *testing.T) {
	filter := Filter{MaxCommits: 5, IncludeCI: true}
	for _, key := range []string{"pr-7", "o/r/issue-7", "o/r/pr-x"} {
		h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) })
		src := &Source{Filter: filter, Client: testClient(h)}
		if item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), key); err == nil {
			t.Errorf("Resolve(%q) = %+v, want an error", key, item)
		}
	}

	for _, path := range []string{"/repos/o/r/pulls/7", "/repos/o/r/pulls/7/commits", "/repos/o/r/commits/sha7/check-runs"} {
		gh := githubtest.New(t, "o/r", "")
		gh.AddIssue(cleanPR(7))
		gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: path, Times: 1})
		src := &Source{Filter: filter, Client: testClient(gh)}
		if item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "o/r/pr-7"); err == nil {
			t.Errorf("Resolve() when %s fails = %+v, want an error", path, item)
		}
	}
}

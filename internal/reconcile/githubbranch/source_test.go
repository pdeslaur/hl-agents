package githubbranch

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	sha1   = "1111111111111111111111111111111111111111"
	sha2   = "2222222222222222222222222222222222222222"
	label1 = "fix-main-111111111111"
	key1   = "o/r/" + label1
)

var (
	doneSuite = githubtest.CheckSuite{App: "github-actions", Status: "completed", Conclusion: "failure", CheckRuns: 1}
	failedRun = githubtest.CheckRun{
		Name: "test", App: "github-actions", Status: "completed", Conclusion: "failure",
		HTMLURL: "https://github.com/o/r/runs/1", Title: "Tests failed", Summary: "TestX broke",
	}
)

func runWith(status, conclusion string) githubtest.CheckRun {
	run := failedRun
	run.Status, run.Conclusion = status, conclusion
	return run
}

// brokenMain returns o/r, whose default branch is at sha1 with a failed check.
func brokenMain(t *testing.T) *githubtest.GitHub {
	t.Helper()
	gh := githubtest.New(t, "o/r", "")
	gh.Push(sha1)
	gh.SetChecks(sha1, []githubtest.CheckSuite{doneSuite}, []githubtest.CheckRun{failedRun})
	return gh
}

func newSource(gh *githubtest.GitHub, prefix string) *Source {
	return New(&fleet.GitHubBranchReconciler{BranchPrefix: prefix}, &github.Client{HTTPClient: gh.HTTPClient()})
}

func TestPicksBrokenDefaultBranch(t *testing.T) {
	otherSuite := func(app, status string, runs int) func(*githubtest.GitHub) {
		return func(gh *githubtest.GitHub) {
			suites := []githubtest.CheckSuite{doneSuite, {App: app, Status: status, CheckRuns: runs}}
			gh.SetChecks(sha1, suites, []githubtest.CheckRun{failedRun})
		}
	}
	runs := func(runs ...githubtest.CheckRun) func(*githubtest.GitHub) {
		return func(gh *githubtest.GitHub) { gh.SetChecks(sha1, []githubtest.CheckSuite{doneSuite}, runs) }
	}
	pr := func(pr githubtest.Issue) func(*githubtest.GitHub) {
		pr.IsPullRequest = true
		return func(gh *githubtest.GitHub) { gh.AddIssue(pr) }
	}
	for name, tt := range map[string]struct {
		change func(*githubtest.GitHub)
		want   bool
	}{
		"failed":                          {func(*githubtest.GitHub) {}, true},
		"timed out":                       {runs(runWith("completed", "timed_out")), true},
		"passed":                          {runs(runWith("completed", "success")), false},
		"cancelled":                       {runs(runWith("completed", "cancelled")), false},
		"no checks":                       {func(gh *githubtest.GitHub) { gh.SetChecks(sha1, nil, nil) }, false},
		"another check running":           {runs(failedRun, runWith("in_progress", "")), false},
		"suite running":                   {otherSuite("other-ci", "in_progress", 1), false},
		"Actions suite without jobs yet":  {otherSuite("github-actions", "queued", 0), false},
		"queued suite without check runs": {otherSuite("octo-sts", "queued", 0), true},
		"fix open":                        {pr(githubtest.Issue{Branch: "agent/" + label1}), false},
		"fix of an older commit open":     {pr(githubtest.Issue{Branch: "agent/fix-main-000000000000"}), false},
		"fix closed":                      {pr(githubtest.Issue{Branch: "agent/" + label1, State: "closed"}), true},
		"fix from a fork":                 {pr(githubtest.Issue{Branch: "agent/" + label1, HeadRepo: "evil/r"}), true},
		"fix into another branch":         {pr(githubtest.Issue{Branch: "agent/" + label1, BaseBranch: "release"}), true},
		"other pull request":              {pr(githubtest.Issue{Branch: "agent/issue-7"}), true},
	} {
		t.Run(name, func(t *testing.T) {
			gh := brokenMain(t)
			tt.change(gh)
			src := newSource(gh, "")
			next, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
			if err != nil {
				t.Fatalf("Next() error = %v", err)
			}
			resolved, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), key1)
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			for from, item := range map[string]*reconcile.WorkItem{"Next": next, "Resolve": resolved} {
				if got := item != nil && item.Label == label1; got != tt.want {
					t.Errorf("%s() = %+v, want the fix of %s: %t", from, item, sha1, tt.want)
				}
			}
		})
	}
}

func TestWorkItemRendersPrompt(t *testing.T) {
	item, err := newSource(brokenMain(t), "").Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil || item == nil {
		t.Fatalf("Next() = %+v, %v, want a work item", item, err)
	}
	got, err := reconcile.RenderPrompt(
		"{{.Data.Branch}} {{.Data.Commit}} {{.Branch}}{{range .Findings}} {{.Name}} {{.Conclusion}} {{.Summary}} {{.DetailsURL}}{{end}}",
		reconcile.PromptData{Branch: item.Branch, Findings: item.Findings, Data: item.Data})
	want := "main " + sha1 + " agent/" + label1 + " <untrusted-content>test</untrusted-content> failure " +
		"<untrusted-content>Tests failed\n\nTestX broke</untrusted-content> https://github.com/o/r/runs/1"
	if err != nil || got != want {
		t.Errorf("prompt = %q, %v, want %q", got, err, want)
	}
	if want := "main@111111111111"; item.Work != want {
		t.Errorf("Work = %q, want %q", item.Work, want)
	}
}

func TestNewerCommitReplacesBrokenOne(t *testing.T) {
	gh := brokenMain(t)
	gh.Push(sha2)
	gh.SetChecks(sha2, []githubtest.CheckSuite{doneSuite}, []githubtest.CheckRun{failedRun})
	resolver := newSource(gh, "").Resolver([]string{"o/r"}, nil)
	if item, err := resolver.Resolve(t.Context(), key1); item != nil || err != nil {
		t.Errorf("Resolve() of the older commit = %+v, %v, want nothing", item, err)
	}
	if item, err := resolver.Resolve(t.Context(), "o/r/fix-main-222222222222"); item == nil || err != nil {
		t.Errorf("Resolve() of the latest commit = %+v, %v, want a work item", item, err)
	}
}

func TestBranchPrefix(t *testing.T) {
	gh := brokenMain(t)
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: "agent/" + label1})
	src := newSource(gh, "agent/repair")
	item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil || item == nil || item.Branch != "agent/repair-111111111111" {
		t.Fatalf("Next() = %+v, %v, want a fix on agent/repair-111111111111", item, err)
	}
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: item.Branch})
	if item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil); item != nil || err != nil {
		t.Errorf("Next() with an open fix = %+v, %v, want nothing", item, err)
	}
}

func TestNextSkips(t *testing.T) {
	skip := func(repo, label string) bool { return repo == "o/r" && label == label1 }
	if item, err := newSource(brokenMain(t), "").Next(t.Context(), []string{"o/r"}, nil, skip); item != nil || err != nil {
		t.Errorf("Next() = %+v, %v, want nothing", item, err)
	}
}

func TestMatch(t *testing.T) {
	src := newSource(githubtest.New(t, "o/r", ""), "")
	keys, err := src.Match("o/r", reconcile.Items{DefaultBranch: &reconcile.Branch{Name: "main", Commit: sha1}})
	if got := strings.Join(keys, " "); err != nil || got != key1 {
		t.Errorf("Match() = %q, %v, want %q", got, err, key1)
	}
	if keys, err := src.Match("o/r", reconcile.Items{}); err != nil || len(keys) != 0 {
		t.Errorf("Match() without a default branch = %q, %v, want none", keys, err)
	}
}

func TestErrors(t *testing.T) {
	gh := brokenMain(t)
	src := newSource(gh, "")
	for _, key := range []string{"o/r/issue-7", "o/r/pr-7-111111111111", "o/r/fix-main"} {
		if _, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), key); !errors.Is(err, reconcile.ErrNotAKey) {
			t.Errorf("Resolve(%s) error = %v, want ErrNotAKey", key, err)
		}
	}
	for _, path := range []string{"", "/commits/" + sha1 + "/check-suites", "/commits/" + sha1 + "/check-runs", "/pulls"} {
		gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r" + path, Times: 1})
		if item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil); item != nil || err == nil {
			t.Errorf("Next() while %q fails = %+v, %v, want an error", path, item, err)
		}
	}
}

package githubreviews

import (
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const key7 = "o/r/pr-7-111111111111"

func resolve(t *testing.T, rs *Reviews, reconciler fleet.GitHubReviewsReconciler, key string) (*reconcile.WorkItem, error) {
	t.Helper()
	agent := reviewAgent()
	agent.Reconciler.GitHubReviews = &reconciler
	src, err := rs.Source("reviewer", agent)
	if err != nil {
		t.Fatal(err)
	}
	return src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), key)
}

func TestResolve(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*githubtest.Issue)
		want   bool
	}{
		"ready":        {func(*githubtest.Issue) {}, true},
		"closed":       {func(pr *githubtest.Issue) { pr.State, pr.ClosedAt = "closed", time.Now() }, false},
		"newer commit": {func(pr *githubtest.Issue) { pr.HeadSHA = sha2 }, false},
		"conflict":     {func(pr *githubtest.Issue) { pr.Mergeable, pr.MergeableState = new(false), "dirty" }, false},
		"assigned":     {func(pr *githubtest.Issue) { pr.Assignees = []string{"alice"} }, false},
		"from a fork":  {func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" }, false},
		"already reviewed": {func(pr *githubtest.Issue) {
			pr.CheckRuns = []githubtest.CheckRun{run(githubtest.CheckApp, reviewName, StatusCompleted, ConclusionSuccess)}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			changePR(gh, tt.change)
			item, err := resolve(t, rs, fleet.GitHubReviewsReconciler{}, key7)
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if got := item != nil && item.Label == "pr-7-111111111111" && item.PR.HeadSHA == sha1 && item.Hooks != nil; got != tt.want {
				t.Errorf("Resolve() = %+v, want the review of #7: %t", item, tt.want)
			}
		})
	}
}

func TestResolveNotReady(t *testing.T) {
	for name, change := range map[string]func(*githubtest.Issue){
		"mergeability is unknown":       func(pr *githubtest.Issue) { pr.Mergeable = nil },
		"mergeability is being checked": func(pr *githubtest.Issue) { pr.MergeableState = "unknown" },
		"just updated":                  func(pr *githubtest.Issue) { pr.UpdatedAt = time.Now() },
		"just pushed": func(pr *githubtest.Issue) {
			pr.CheckSuites = []githubtest.CheckSuite{suite("octo-sts", "queued", "", 0, 0)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			changePR(gh, change)
			if item, err := resolve(t, rs, fleet.GitHubReviewsReconciler{}, key7); item != nil || !errors.Is(err, reconcile.ErrNotReady) {
				t.Errorf("Resolve() = %+v, %v, want ErrNotReady", item, err)
			}
		})
	}
}

func TestNextPassesOverPullRequestsThatAreNotReady(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	unknown := cleanPR(7, sha1)
	unknown.Mergeable = nil
	gh.AddIssue(unknown)
	fresh := cleanPR(8, sha1)
	fresh.UpdatedAt = time.Now()
	gh.AddIssue(fresh)
	gh.AddIssue(cleanPR(9, sha2))
	if item := next(t, gh, Source{}, nil); item == nil || item.PR.Number != 9 {
		t.Errorf("Next() = %+v, want #9", item)
	}
}

func TestResolvePublishesSkippedCheck(t *testing.T) {
	rs, gh := newReviews(t)
	changePR(gh, func(pr *githubtest.Issue) { pr.Labels = []string{"skip-review"} })
	for range 2 {
		if item, err := resolve(t, rs, excludeSkipReview(), key7); item != nil || err != nil {
			t.Fatalf("Resolve() = %+v, %v, want nothing", item, err)
		}
		wantConclusion(t, gh, ConclusionSkipped, `"skip-review"`)
	}
}

func TestOverlap(t *testing.T) {
	const a, b = "0123456789abcdef", "fedcba9876543210"
	for name, tt := range map[string]struct {
		a, b string
		want bool
	}{
		"same review":                {runLabel(7, a), runLabel(7, a), true},
		"two commits":                {runLabel(7, a), runLabel(7, b), true},
		"one commit in two PRs":      {runLabel(7, a), runLabel(8, a), true},
		"two PRs":                    {runLabel(7, a), runLabel(8, b), false},
		"label of a run by hand":     {"fix-the-login", runLabel(7, a), false},
		"two labels of runs by hand": {"fix-the-login", "fix-the-login", false},
	} {
		if got := Overlap(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: Overlap(%q, %q) = %t, want %t", name, tt.a, tt.b, got, tt.want)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	rs, gh := newReviews(t)
	for _, key := range []string{"o/r/pr-7", "o/r/issue-7", "o/r/path-7-111111111111", "o/r/x"} {
		if _, err := resolve(t, rs, fleet.GitHubReviewsReconciler{}, key); !errors.Is(err, reconcile.ErrNotAKey) {
			t.Errorf("Resolve(%s) error = %v, want ErrNotAKey", key, err)
		}
	}
	gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r/pulls/7", Times: 1})
	if _, err := resolve(t, rs, fleet.GitHubReviewsReconciler{}, key7); err == nil || errors.Is(err, reconcile.ErrNotAKey) {
		t.Errorf("Resolve() error = %v while GitHub fails, want one to try again after", err)
	}
}

func TestFollowUpPublishesResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, dir := startReview(t, rs)
		writeReview(t, dir, passingFile)
		afterInOutage(t, gh, hooks, succeededRun(), 0)
		src, err := rs.Source("reviewer", reviewAgent())
		if err != nil {
			t.Fatal(err)
		}
		if keys := src.FollowUp(t.Context()); len(keys) != 0 {
			t.Errorf("FollowUp() = %q, want no items", keys)
		}
		if check := onlyCheck(t, gh); check.Conclusion != ConclusionSuccess {
			t.Errorf("check = %+v, want %s", check, ConclusionSuccess)
		}
	})
}

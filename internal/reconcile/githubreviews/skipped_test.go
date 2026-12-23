package githubreviews

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// pollWith returns the next review of a reviewer with reconciler.
func pollWith(t *testing.T, rs *Reviews, reconciler fleet.GitHubReviewsReconciler) *reconcile.WorkItem {
	t.Helper()
	agent := reviewAgent()
	agent.Reconciler.GitHubReviews = &reconciler
	src, err := rs.Source("reviewer", agent)
	if err != nil {
		t.Fatal(err)
	}
	item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil {
		t.Fatalf("Next() err = %v", err)
	}
	return item
}

// changePR changes #7.
func changePR(gh *githubtest.GitHub, change func(*githubtest.Issue)) {
	pr := gh.Issue(7)
	change(&pr)
	gh.AddIssue(pr)
}

func excludeSkipReview() fleet.GitHubReviewsReconciler {
	return fleet.GitHubReviewsReconciler{BranchPrefix: "agent/", ExcludeLabels: []string{"skip-review"}}
}

func TestSkippedCheckIsPublishedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		reconciler fleet.GitHubReviewsReconciler
		change     func(*githubtest.Issue)
		reason     string
	}{
		"excluded label": {excludeSkipReview(), func(pr *githubtest.Issue) { pr.Labels = []string{"Skip-Review"} }, `"skip-review"`},
		"excluded label with a conflict": {excludeSkipReview(), func(pr *githubtest.Issue) {
			pr.Labels, pr.Mergeable, pr.MergeableState = []string{"skip-review"}, new(false), "dirty"
		}, `"skip-review"`},
		"no path changed": {fleet.GitHubReviewsReconciler{Paths: []string{"internal/*", "cmd/*"}}, func(*githubtest.Issue) {}, "internal/*, cmd/*"},
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			changePR(gh, tc.change)
			for i := range 2 {
				if item := pollWith(t, rs, tc.reconciler); item != nil {
					t.Fatalf("poll %d: Next() = %+v, want nil", i+1, item)
				}
				check := onlyCheck(t, gh)
				if check.Name != reviewName {
					t.Errorf("poll %d: check = %q, want %q", i+1, check.Name, reviewName)
				}
				wantConclusion(t, gh, ConclusionSkipped, tc.reason)
			}
			writes := gh.Writes()
			if len(writes) != 1 || writes[0].Token != checksToken {
				t.Errorf("writes = %+v, want one with %q", writes, checksToken)
			}
		})
	}
}

func TestRemovedLabelGetsReview(t *testing.T) {
	rs, gh := newReviews(t)
	changePR(gh, func(pr *githubtest.Issue) { pr.Labels = []string{"skip-review"} })
	if item := pollWith(t, rs, excludeSkipReview()); item != nil {
		t.Fatalf("with the label: Next() = %+v, want nil", item)
	}
	changePR(gh, func(pr *githubtest.Issue) { pr.Labels = nil })
	item := pollWith(t, rs, excludeSkipReview())
	if item == nil || item.PR.HeadSHA != sha1 {
		t.Fatalf("without the label: Next() = %+v, want #7 at %s", item, sha1)
	}
	if _, err := item.Hooks.Before(t.Context()); err != nil {
		t.Fatal(err)
	}
	item.Hooks.After(t.Context(), reconcile.End{Result: reconcile.Failed})
	if item := pollWith(t, rs, excludeSkipReview()); item != nil {
		t.Errorf("after the review: Next() = %+v, want nil", item)
	}
}

func TestSkippedCheckLeavesOwnCheckAlone(t *testing.T) {
	for name, own := range map[string]githubtest.CheckRun{
		"published review": run(githubtest.CheckApp, reviewName, StatusCompleted, ConclusionFailure),
		"unfinished run":   run(githubtest.CheckApp, reviewName, StatusInProgress, ""),
		"skipped check of an app that reviews don't use": run("other-sts", reviewName, StatusCompleted, ConclusionSkipped),
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t, own)
			changePR(gh, func(pr *githubtest.Issue) { pr.Labels = []string{"skip-review"} })
			if item := pollWith(t, rs, excludeSkipReview()); item != nil {
				t.Errorf("Next() = %+v, want nil", item)
			}
			if got := onlyCheck(t, gh); got != own {
				t.Errorf("check = %+v, want %+v", got, own)
			}
		})
	}
}

func TestOtherFiltersGetNoCheck(t *testing.T) {
	for name, change := range map[string]func(*githubtest.Issue){
		"branch":   func(pr *githubtest.Issue) { pr.Branch = "fix" },
		"assigned": func(pr *githubtest.Issue) { pr.Assignees = []string{"alice"} },
		"fork":     func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" },
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			changePR(gh, func(pr *githubtest.Issue) {
				pr.Labels = []string{"skip-review"}
				change(pr)
			})
			reconciler := excludeSkipReview()
			reconciler.Paths = []string{"internal/*"}
			if item := pollWith(t, rs, reconciler); item != nil {
				t.Errorf("Next() = %+v, want nil", item)
			}
			if writes := gh.Writes(); len(writes) != 0 {
				t.Errorf("writes = %+v, want none", writes)
			}
		})
	}
}

func TestChangedPathGetsReview(t *testing.T) {
	for name, files := range map[string][]githubtest.File{
		"file in a subfolder of a match":  {{Path: "README.md"}, {Path: "internal/github/githubtest/graphql.go"}},
		"file moved out of a match":       {{Path: "old/a.go", PreviousPath: "internal/a/a.go"}},
		"more files than GitHub can list": slices.Repeat([]githubtest.File{{Path: "README.md"}}, github.MaxPullRequestFiles),
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			changePR(gh, func(pr *githubtest.Issue) { pr.Files = files })
			if item := pollWith(t, rs, fleet.GitHubReviewsReconciler{Paths: []string{"internal/*"}}); item == nil {
				t.Error("Next() = nil, want #7")
			}
			if writes := gh.Writes(); len(writes) != 0 {
				t.Errorf("writes = %+v, want none", writes)
			}
		})
	}
}

func TestPollGoesOnWhenSkippedCheckFails(t *testing.T) {
	rs, gh := newReviews(t)
	changePR(gh, func(pr *githubtest.Issue) { pr.Labels = []string{"skip-review"} })
	gh.AddIssue(cleanPR(8, sha2))
	gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: checksPath, Times: 1})
	if item := pollWith(t, rs, excludeSkipReview()); item == nil || item.PR.Number != 8 {
		t.Fatalf("Next() = %+v, want #8", item)
	}
	if item := pollWith(t, rs, excludeSkipReview()); item == nil {
		t.Fatal("second poll: Next() = nil, want #8")
	}
	if check := onlyCheck(t, gh); check.Conclusion != ConclusionSkipped || !strings.Contains(check.Title, "skip-review") {
		t.Errorf("check after the second poll = %+v, want it skipped", check)
	}
}

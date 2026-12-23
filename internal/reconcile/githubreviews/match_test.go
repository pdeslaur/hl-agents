package githubreviews

import (
	"slices"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// keysOfNext returns the keys of all items that Next gives, by passing over those it gave before.
func keysOfNext(t *testing.T, src *Source, repo string) []string {
	t.Helper()
	var keys []string
	for {
		item, err := src.Next(t.Context(), []string{repo}, nil, func(repo, label string) bool {
			return slices.Contains(keys, reconcile.ItemKey(repo, label))
		})
		if err != nil {
			t.Fatalf("Next() error = %v", err)
		}
		if item == nil {
			return keys
		}
		keys = append(keys, reconcile.ItemKey(item.Repo, item.Label))
	}
}

func TestMatchSelectsWhatNextPicks(t *testing.T) {
	const sha3, sha4 = "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444"
	rs, gh := newReviews(t)
	for _, pr := range []githubtest.Issue{cleanPR(8, sha2), cleanPR(9, sha3), cleanPR(10, sha4)} {
		switch pr.Number {
		case 8:
			pr.Labels = []string{"skip-review"}
		case 9:
			pr.Assignees = []string{"alice"}
		case 10:
			pr.HeadRepo = "evil/r"
		}
		gh.AddIssue(pr)
	}
	pr7, pr8, pr9 := "o/r/pr-7-111111111111", "o/r/pr-8-222222222222", "o/r/pr-9-333333333333"

	check := func(t *testing.T, reconciler fleet.GitHubReviewsReconciler, want, wantNext []string) {
		t.Helper()
		agent := reviewAgent()
		agent.Reconciler.GitHubReviews = &reconciler
		src, err := rs.Source("reviewer", agent)
		if err != nil {
			t.Fatal(err)
		}
		prs, err := rs.Client.ListAllOpenPullRequests(t.Context(), "", "o/r")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := src.Match("o/r", reconcile.Items{PullRequests: prs}); err != nil || !slices.Equal(got, want) {
			t.Errorf("Match() = %q, %v, want %q", got, err, want)
		}
		src.publish = nil // so that Next leaves the unpublished result alone
		if got := keysOfNext(t, src, "o/r"); !slices.Equal(got, wantNext) {
			t.Errorf("Next() gives %q, want %q", got, wantNext)
		}
	}
	for name, tt := range map[string]struct {
		reconciler     fleet.GitHubReviewsReconciler
		want, wantNext []string
	}{
		"no filter": {fleet.GitHubReviewsReconciler{}, []string{pr7, pr8}, []string{pr7, pr8}},
		"assigned":  {fleet.GitHubReviewsReconciler{SkipAssigned: new(false)}, []string{pr7, pr8, pr9}, []string{pr7, pr8, pr9}},
		// Its lookup publishes the skipped check.
		"excluded label": {fleet.GitHubReviewsReconciler{ExcludeLabels: []string{"skip-review"}}, []string{pr7, pr8}, []string{pr7}},
	} {
		t.Run(name, func(t *testing.T) { check(t, tt.reconciler, tt.want, tt.wantNext) })
	}

	t.Run("unpublished result", func(t *testing.T) {
		store, err := rs.unpublished()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.add(unpublishedResult{Repo: "o/r", Review: savedReview{CheckName: reviewName, Commit: sha1, PR: 7}}); err != nil {
			t.Fatal(err)
		}
		check(t, fleet.GitHubReviewsReconciler{}, []string{pr8}, []string{pr8})
	})
}

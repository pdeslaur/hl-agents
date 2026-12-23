package githubprs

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
	gh := githubtest.New(t, "o/r", "")
	for number, change := range map[int]func(*githubtest.Issue){
		1: func(pr *githubtest.Issue) { pr.Author, pr.Labels = "alice", []string{"Autofix"} },
		2: func(pr *githubtest.Issue) { pr.Branch = "feature" },
		3: func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" },
		4: func(pr *githubtest.Issue) { pr.Assignees = []string{"alice"} },
		5: func(pr *githubtest.Issue) { pr.Labels = []string{"needs-human"} },
	} {
		pr := conflictedPR(number)
		change(&pr)
		gh.AddIssue(pr)
	}

	for name, tt := range map[string]struct {
		reconciler fleet.GitHubPRsReconciler
		want       []string
	}{
		"no filter":      {fleet.GitHubPRsReconciler{}, []string{"o/r/pr-1", "o/r/pr-2", "o/r/pr-5"}},
		"branch":         {fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}, []string{"o/r/pr-1", "o/r/pr-5"}},
		"label":          {fleet.GitHubPRsReconciler{Label: "autofix"}, []string{"o/r/pr-1"}},
		"excluded label": {fleet.GitHubPRsReconciler{ExcludeLabels: []string{"needs-human"}}, []string{"o/r/pr-1", "o/r/pr-2"}},
		"author":         {fleet.GitHubPRsReconciler{Authors: []string{"Alice"}}, []string{"o/r/pr-1"}},
		"assigned":       {fleet.GitHubPRsReconciler{SkipAssigned: new(false)}, []string{"o/r/pr-1", "o/r/pr-2", "o/r/pr-4", "o/r/pr-5"}},
	} {
		t.Run(name, func(t *testing.T) {
			src := New(&tt.reconciler, testClient(gh))
			if got := keysOfNext(t, src, "o/r"); !slices.Equal(got, tt.want) {
				t.Errorf("Next() gives %q, want %q", got, tt.want)
			}
			prs, err := src.Client.ListAllOpenPullRequests(t.Context(), "", "o/r")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := src.Match("o/r", reconcile.Items{PullRequests: prs}); err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("Match() = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

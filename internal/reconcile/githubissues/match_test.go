package githubissues

import (
	"slices"
	"testing"
	"time"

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

func matchAll(t *testing.T, src *Source, repo string) []string {
	t.Helper()
	issues, err := src.Client.ListAllOpenIssues(t.Context(), "", repo)
	if err != nil {
		t.Fatal(err)
	}
	prs, err := src.Client.ListAllOpenPullRequests(t.Context(), "", repo)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := src.Match(repo, reconcile.Items{Issues: issues, PullRequests: prs})
	if err != nil {
		t.Fatalf("Match() error = %v", err)
	}
	return keys
}

func TestMatchSelectsWhatNextPicks(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.AddIssue(githubtest.Issue{Number: 1, Author: "alice", Labels: []string{"Agent", "ready"}})
	gh.AddIssue(githubtest.Issue{Number: 2, Author: "alice"})
	gh.AddIssue(githubtest.Issue{Number: 3, Author: "bob", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 4, Author: "alice", Labels: []string{"agent", "Needs-Human"}})
	gh.AddIssue(githubtest.Issue{Number: 5, Author: "alice", Labels: []string{"agent"}, OpenBlockers: 1})
	gh.AddIssue(githubtest.Issue{Number: 6, Author: "alice", Labels: []string{"agent"}, SubIssues: 1})
	gh.AddIssue(githubtest.Issue{Number: 7, Author: "alice", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 8, IsPullRequest: true, Branch: "agent/issue-7", Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 9, State: "closed", ClosedAt: time.Now(), Labels: []string{"agent"}})

	for name, tt := range map[string]struct {
		reconciler fleet.GitHubIssuesReconciler
		want       []string
	}{
		"no filter":       {fleet.GitHubIssuesReconciler{}, []string{"o/r/issue-1", "o/r/issue-2", "o/r/issue-3", "o/r/issue-4"}},
		"label":           {fleet.GitHubIssuesReconciler{Label: "agent"}, []string{"o/r/issue-1", "o/r/issue-3", "o/r/issue-4"}},
		"two labels":      {fleet.GitHubIssuesReconciler{Label: "agent,ready"}, []string{"o/r/issue-1"}},
		"excluded label":  {fleet.GitHubIssuesReconciler{ExcludeLabels: []string{"needs-human"}}, []string{"o/r/issue-1", "o/r/issue-2", "o/r/issue-3"}},
		"author":          {fleet.GitHubIssuesReconciler{Authors: []string{"Bob"}}, []string{"o/r/issue-3"}},
		"any rule":        {fleet.GitHubIssuesReconciler{Any: []fleet.GitHubIssuesRule{{Label: "ready"}, {Authors: []string{"bob"}}}}, []string{"o/r/issue-1", "o/r/issue-3"}},
		"include blocked": {fleet.GitHubIssuesReconciler{Label: "agent", Authors: []string{"alice"}, IncludeBlocked: true}, []string{"o/r/issue-1", "o/r/issue-4", "o/r/issue-5", "o/r/issue-6"}},
	} {
		t.Run(name, func(t *testing.T) {
			src := New(&tt.reconciler, testClient(gh))
			if got := keysOfNext(t, src, "o/r"); !slices.Equal(got, tt.want) {
				t.Errorf("Next() gives %q, want %q", got, tt.want)
			}
			if got := matchAll(t, src, "o/r"); !slices.Equal(got, tt.want) {
				t.Errorf("Match() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMatchLeavesOutOpenQuestion(t *testing.T) {
	var resets []string
	qs, _ := newQuestions(t, &resets)
	ask(t, qs, 1)
	src := qs.Source("worker", askingAgent())
	want := []string{"o/r/issue-2"}
	if got := keysOfNext(t, src, askRepo); !slices.Equal(got, want) {
		t.Errorf("Next() gives %q, want %q", got, want)
	}
	if got := matchAll(t, src, askRepo); !slices.Equal(got, want) {
		t.Errorf("Match() = %q, want %q", got, want)
	}
}

package dispatcher

import (
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func sourceOf(t *testing.T, reconciler *fleet.Reconciler) (reconcile.Source, error) {
	agent := testAgent()
	agent.Reconciler = reconciler
	return newTestServer(t, t.TempDir(), "dev", agent).sourceFor("dev", agent)
}

func TestSourceForGitHubPRs(t *testing.T) {
	src, err := sourceOf(t, &fleet.Reconciler{
		GitHubPRs: &fleet.GitHubPRsReconciler{
			BranchPrefix:  "agent/",
			ExcludeLabels: []string{"needs-human"},
		},
	})
	if err != nil {
		t.Fatalf("sourceFor(githubPRs) error = %v", err)
	}
	ps, ok := src.(*githubprs.Source)
	if !ok {
		t.Fatalf("sourceFor(githubPRs) = %T, want *githubprs.Source", src)
	}
	if ps.Filter.BranchPrefix != "agent/" || !ps.Filter.SkipAssigned || ps.Filter.MaxCommits != 5 || !ps.Filter.IncludeCI || !ps.Filter.IncludeConflicts || !ps.Filter.IncludeReviews || ps.Filter.IncludeComments || len(ps.Filter.Reviewers) != 0 {
		t.Fatalf("unexpected default filter: %+v", ps.Filter)
	}

	src2, err := sourceOf(t, &fleet.Reconciler{
		GitHubPRs: &fleet.GitHubPRsReconciler{
			SkipAssigned:     new(false),
			MaxCommits:       3,
			IncludeCI:        new(false),
			IncludeConflicts: new(true),
			IncludeReviews:   new(false),
			IncludeComments:  new(true),
			Reviewers:        []string{"alice"},
		},
	})
	if err != nil {
		t.Fatalf("sourceFor(explicit) error = %v", err)
	}
	ps2 := src2.(*githubprs.Source)
	if ps2.Filter.SkipAssigned || ps2.Filter.MaxCommits != 3 || ps2.Filter.IncludeCI || !ps2.Filter.IncludeConflicts || ps2.Filter.IncludeReviews || !ps2.Filter.IncludeComments || len(ps2.Filter.Reviewers) != 1 || ps2.Filter.Reviewers[0] != "alice" {
		t.Fatalf("unexpected explicit filter: %+v", ps2.Filter)
	}

	if _, err := sourceOf(t, &fleet.Reconciler{
		GitHubIssues: &fleet.GitHubIssuesReconciler{},
		GitHubPRs:    &fleet.GitHubPRsReconciler{},
	}); err == nil {
		t.Fatal("expected error when both githubIssues and githubPRs are set")
	}
}

func TestSourceForGitHubPaths(t *testing.T) {
	src, err := sourceOf(t, &fleet.Reconciler{
		GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}},
	})
	if err != nil {
		t.Fatalf("sourceFor(githubPaths) error = %v", err)
	}
	ps, ok := src.(*githubpaths.Source)
	if !ok || !slices.Equal(ps.PathsFor("example/app"), []string{"internal/*"}) {
		t.Fatalf("sourceFor(githubPaths) = %#v", src)
	}

	if _, err := sourceOf(t, &fleet.Reconciler{
		GitHubIssues: &fleet.GitHubIssuesReconciler{},
		GitHubPaths:  &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}},
	}); err == nil {
		t.Fatal("expected error when both githubIssues and githubPaths are set")
	}
}

func TestSourceForRefusesInvalidReconciler(t *testing.T) {
	for name, tc := range map[string]struct {
		reconciler *fleet.Reconciler
		want       string
	}{
		"no kind":             {&fleet.Reconciler{}, "must set one of"},
		"empty path":          {&fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{""}}}, "githubPaths reconciler contains an empty path pattern"},
		"invalid path":        {&fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/["}}}, "githubPaths reconciler invalid pattern"},
		"empty review path":   {&fleet.Reconciler{GitHubReviews: &fleet.GitHubReviewsReconciler{Paths: []string{""}}}, "githubReviews reconciler contains an empty path pattern"},
		"invalid review path": {&fleet.Reconciler{GitHubReviews: &fleet.GitHubReviewsReconciler{Paths: []string{"internal/["}}}, "githubReviews reconciler invalid pattern"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := sourceOf(t, tc.reconciler); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("sourceFor() err = %v, want %q", err, tc.want)
			}
		})
	}
}

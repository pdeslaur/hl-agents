package dispatcher

import (
	"slices"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestSourceForGitHubPRs(t *testing.T) {
	src, err := sourceFor(&fleet.Trigger{
		GitHubPRs: &fleet.GitHubPRsTrigger{
			BranchPrefix:  "agent/",
			ExcludeLabels: []string{"needs-human"},
		},
	}, nil)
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

	src2, err := sourceFor(&fleet.Trigger{
		GitHubPRs: &fleet.GitHubPRsTrigger{
			SkipAssigned:     new(false),
			MaxCommits:       3,
			IncludeCI:        new(false),
			IncludeConflicts: new(true),
			IncludeReviews:   new(false),
			IncludeComments:  new(true),
			Reviewers:        []string{"alice"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("sourceFor(explicit) error = %v", err)
	}
	ps2 := src2.(*githubprs.Source)
	if ps2.Filter.SkipAssigned || ps2.Filter.MaxCommits != 3 || ps2.Filter.IncludeCI || !ps2.Filter.IncludeConflicts || ps2.Filter.IncludeReviews || !ps2.Filter.IncludeComments || len(ps2.Filter.Reviewers) != 1 || ps2.Filter.Reviewers[0] != "alice" {
		t.Fatalf("unexpected explicit filter: %+v", ps2.Filter)
	}

	if _, err := sourceFor(&fleet.Trigger{
		GitHubIssues: &fleet.GitHubIssuesTrigger{},
		GitHubPRs:    &fleet.GitHubPRsTrigger{},
	}, nil); err == nil {
		t.Fatal("expected error when both githubIssues and githubPRs are set")
	}
}

func TestSourceForGitHubPaths(t *testing.T) {
	src, err := sourceFor(&fleet.Trigger{
		GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}},
	}, nil)
	if err != nil {
		t.Fatalf("sourceFor(githubPaths) error = %v", err)
	}
	ps, ok := src.(*githubpaths.Source)
	if !ok || !slices.Equal(ps.Paths, []string{"internal/*"}) {
		t.Fatalf("sourceFor(githubPaths) = %#v", src)
	}

	if _, err := sourceFor(&fleet.Trigger{
		GitHubIssues: &fleet.GitHubIssuesTrigger{},
		GitHubPaths:  &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}},
	}, nil); err == nil {
		t.Fatal("expected error when both githubIssues and githubPaths are set")
	}
}

package dispatcher

import (
	"errors"
	"net/http"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// sourceFor builds the reconcile.Source corresponding to an agent's configured Trigger.
func sourceFor(t *fleet.Trigger, client *http.Client) (reconcile.Source, error) {
	if t == nil {
		return nil, errors.New("trigger is nil")
	}
	count := 0
	if t.GitHubIssues != nil {
		count++
	}
	if t.GitHubPaths != nil {
		count++
	}
	if t.GitHubPRs != nil {
		count++
	}
	if count > 1 {
		return nil, errors.New("trigger must set only one of githubIssues, githubPaths, or githubPRs")
	}
	if t.GitHubIssues != nil {
		return githubissues.New(t.GitHubIssues, &github.Client{HTTPClient: client}), nil
	}
	if t.GitHubPaths != nil {
		if len(t.GitHubPaths.Paths) == 0 {
			return nil, errors.New("githubPaths trigger requires at least one path pattern")
		}
		return &reconcile.GitHubPathsSource{
			Paths:  t.GitHubPaths.Paths,
			Poller: &reconcile.GitHubPoller{Client: &github.Client{HTTPClient: client}},
		}, nil
	}
	if t.GitHubPRs != nil {
		if t.GitHubPRs.MaxCommits < 0 {
			return nil, errors.New("githubPRs trigger maxCommits must be positive")
		}
		maxCommits := t.GitHubPRs.MaxCommits
		if maxCommits == 0 {
			maxCommits = reconcile.DefaultMaxPRCommits
		}
		return &reconcile.GitHubPRsSource{
			Filter: reconcile.PRFilter{
				PRSelector: reconcile.PRSelector{
					BranchPrefix:  t.GitHubPRs.BranchPrefix,
					Label:         t.GitHubPRs.Label,
					ExcludeLabels: t.GitHubPRs.ExcludeLabels,
					Authors:       t.GitHubPRs.Authors,
					SkipAssigned:  boolDefault(t.GitHubPRs.SkipAssigned, true),
				},
				MaxCommits:       maxCommits,
				IncludeCI:        boolDefault(t.GitHubPRs.IncludeCI, true),
				IncludeConflicts: boolDefault(t.GitHubPRs.IncludeConflicts, true),
				IncludeReviews:   boolDefault(t.GitHubPRs.IncludeReviews, true),
				IncludeComments:  boolDefault(t.GitHubPRs.IncludeComments, false),
				Reviewers:        t.GitHubPRs.Reviewers,
			},
			Poller: &reconcile.GitHubPoller{Client: &github.Client{HTTPClient: client}},
		}, nil
	}
	return nil, errors.New("unsupported or empty trigger")
}

func boolDefault(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

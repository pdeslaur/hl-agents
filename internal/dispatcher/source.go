package dispatcher

import (
	"errors"
	"net/http"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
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
		return githubprs.New(t.GitHubPRs, &github.Client{HTTPClient: client}), nil
	}
	return nil, errors.New("unsupported or empty trigger")
}

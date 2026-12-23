package dispatcher

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubreviews"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// triggers is what the triggers of all agents share. It's set on first use.
type triggers struct {
	once      sync.Once
	client    *github.Client
	audits    *githubpaths.Audits
	questions *githubissues.Questions
	reviews   *githubreviews.Reviews
}

func (s *Server) sharedTriggers() *triggers {
	t := &s.triggers
	t.once.Do(func() {
		t.client = s.GitHub
		if t.client == nil {
			t.client = &github.Client{}
		}
		t.audits = &githubpaths.Audits{StateDir: s.Config.StateDir, Auth: s.GitHubAuth, Client: t.client, ToolBinary: s.ToolBinary, Now: s.now}
		t.questions = &githubissues.Questions{
			Store:         s.Questions,
			Auth:          s.GitHubAuth,
			Client:        t.client,
			StateDir:      s.Config.StateDir,
			ToolBinary:    s.ToolBinary,
			Poll:          s.triggerPoll,
			ResetAttempts: s.resetAttempts,
		}
		t.reviews = &githubreviews.Reviews{StateDir: s.Config.StateDir, Auth: s.GitHubAuth, Client: t.client, ToolBinary: s.ToolBinary, Now: s.now}
	})
	return t
}

// triggerRoots returns the folders that hold each run's temporary folders from
// its trigger, for every trigger there is.
func triggerRoots(stateDir string) []string {
	return []string{githubpaths.FindingsRoot(stateDir), githubissues.RunsRoot(stateDir), githubreviews.ReviewsRoot(stateDir)}
}

// hooksFrom restores the hooks of the trigger that saved state, which the agent
// may no longer have. It returns nil when no trigger did.
func (s *Server) hooksFrom(agentName string, agent fleet.Agent, repo string, issue int, state json.RawMessage) (reconcile.Hooks, error) {
	shared := s.sharedTriggers()
	if hooks, err := shared.audits.Restore(agentName, agent, repo, state); hooks != nil || err != nil {
		return hooks, err
	}
	if hooks, err := shared.reviews.Restore(repo, state); hooks != nil || err != nil {
		return hooks, err
	}
	return shared.questions.Restore(agentName, agent, repo, issue, state)
}

// sourceFor builds the reconcile.Source corresponding to an agent's configured Trigger.
func (s *Server) sourceFor(agentName string, agent fleet.Agent) (reconcile.Source, error) {
	t := agent.Trigger
	if t == nil {
		return nil, errors.New("trigger is nil")
	}
	shared := s.sharedTriggers()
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
	if t.GitHubReviews != nil {
		count++
	}
	if count > 1 {
		return nil, errors.New("trigger must set only one of githubIssues, githubPaths, githubPRs, or githubReviews")
	}
	if t.GitHubIssues != nil {
		return shared.questions.Source(agentName, agent), nil
	}
	if t.GitHubPaths != nil {
		if len(t.GitHubPaths.Paths) == 0 {
			return nil, errors.New("githubPaths trigger requires at least one path pattern")
		}
		return shared.audits.Source(agentName, agent)
	}
	if t.GitHubPRs != nil {
		if t.GitHubPRs.MaxCommits < 0 {
			return nil, errors.New("githubPRs trigger maxCommits must be positive")
		}
		return githubprs.New(t.GitHubPRs, shared.client), nil
	}
	if t.GitHubReviews != nil {
		return shared.reviews.Source(agentName, agent)
	}
	return nil, errors.New("unsupported or empty trigger")
}

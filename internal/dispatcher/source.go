package dispatcher

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubbranch"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubreviews"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// triggers is what the reconcilers of all agents share. It's set on first use.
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

// triggerRoots returns the folders that hold each run's temporary folders from its reconciler, for every reconciler.
func triggerRoots(stateDir string) []string {
	return []string{githubpaths.FindingsRoot(stateDir), githubissues.RunsRoot(stateDir), githubreviews.ReviewsRoot(stateDir)}
}

// hooksFrom restores the hooks of the reconciler that saved state, which the agent may no longer have, or returns nil.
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

func (s *Server) sourceFor(agentName string, agent fleet.Agent) (reconcile.Source, error) {
	t := agent.Reconciler
	if t == nil {
		return nil, errors.New("reconciler is nil")
	}
	if err := t.Check(agent.Repos); err != nil {
		return nil, err
	}
	shared := s.sharedTriggers()
	if t.GitHubIssues != nil {
		return shared.questions.Source(agentName, agent), nil
	}
	if t.GitHubPaths != nil {
		return shared.audits.Source(agentName, agent)
	}
	if t.GitHubPRs != nil {
		return githubprs.New(t.GitHubPRs, shared.client), nil
	}
	if t.GitHubReviews != nil {
		return shared.reviews.Source(agentName, agent)
	}
	if t.GitHubBranch != nil {
		return githubbranch.New(t.GitHubBranch, shared.client), nil
	}
	return nil, errors.New("unsupported reconciler")
}

// Package reconcile defines composable host-side work sources (triggers) and
// prompt template rendering so hl-agentd only boots a microVM when actionable
// work exists.
package reconcile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"text/template"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// TokenFunc mints a short-lived auth token scoped to repo when configured.
type TokenFunc func(ctx context.Context, repo string) (string, error)

// SkipFunc reports whether to pass over a work item, by its repo and label.
type SkipFunc func(repo, label string) bool

// WorkItem is one unit of actionable work discovered by a trigger Source.
type WorkItem struct {
	Repo   string
	Label  string
	Branch string
	// CheckoutExisting checks out Branch from origin instead of cutting a
	// fresh agent/<label> branch from the default branch.
	CheckoutExisting bool
	Issue            *Issue
	PR               *PullRequest
	Findings         []PRFinding
	Data             any
}

// Source polls an external system for the next actionable WorkItem.
// Items that skip reports are passed over.
// It returns (nil, nil) when no actionable work is pending.
type Source interface {
	Next(ctx context.Context, repos []string, tokenFor TokenFunc, skip SkipFunc) (*WorkItem, error)
}

// PromptData holds the template variables exposed to an agent's CUE-defined
// prompt template.
type PromptData struct {
	Agent    string
	Repo     string
	Label    string
	Branch   string
	Issue    *Issue
	PR       *PullRequest
	Findings []PRFinding
	Data     any
}

// RenderPrompt evaluates an agent's Go text/template prompt with data.
func RenderPrompt(tmplStr string, data PromptData) (string, error) {
	t, err := template.New("prompt").Option("missingkey=error").Parse(tmplStr)
	if err != nil {
		return "", fmt.Errorf("parse prompt template: %w", err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute prompt template: %w", err)
	}
	return strings.TrimSpace(buf.String()), nil
}

// SourceFor builds the Source corresponding to an agent's configured Trigger.
func SourceFor(t *fleet.Trigger, client *http.Client) (Source, error) {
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
		anyRules := make([]IssueRule, 0, len(t.GitHubIssues.Any))
		for _, r := range t.GitHubIssues.Any {
			anyRules = append(anyRules, IssueRule{
				Label:   r.Label,
				Authors: r.Authors,
			})
		}
		return &GitHubIssuesSource{
			Filter: IssueFilter{
				Label:          t.GitHubIssues.Label,
				ExcludeLabels:  t.GitHubIssues.ExcludeLabels,
				Authors:        t.GitHubIssues.Authors,
				Any:            anyRules,
				IncludeBlocked: t.GitHubIssues.IncludeBlocked,
			},
			Poller: &GitHubPoller{Client: &github.Client{HTTPClient: client}},
		}, nil
	}
	if t.GitHubPaths != nil {
		if len(t.GitHubPaths.Paths) == 0 {
			return nil, errors.New("githubPaths trigger requires at least one path pattern")
		}
		return &GitHubPathsSource{
			Paths:  t.GitHubPaths.Paths,
			Poller: &GitHubPoller{Client: &github.Client{HTTPClient: client}},
		}, nil
	}
	if t.GitHubPRs != nil {
		if t.GitHubPRs.MaxCommits < 0 {
			return nil, errors.New("githubPRs trigger maxCommits must be positive")
		}
		maxCommits := t.GitHubPRs.MaxCommits
		if maxCommits == 0 {
			maxCommits = DefaultMaxPRCommits
		}
		return &GitHubPRsSource{
			Filter: PRFilter{
				BranchPrefix:     t.GitHubPRs.BranchPrefix,
				Label:            t.GitHubPRs.Label,
				ExcludeLabels:    t.GitHubPRs.ExcludeLabels,
				Authors:          t.GitHubPRs.Authors,
				SkipAssigned:     boolDefault(t.GitHubPRs.SkipAssigned, true),
				MaxCommits:       maxCommits,
				IncludeCI:        boolDefault(t.GitHubPRs.IncludeCI, true),
				IncludeConflicts: boolDefault(t.GitHubPRs.IncludeConflicts, true),
				IncludeReviews:   boolDefault(t.GitHubPRs.IncludeReviews, true),
				IncludeComments:  boolDefault(t.GitHubPRs.IncludeComments, false),
				Reviewers:        t.GitHubPRs.Reviewers,
			},
			Poller: &GitHubPoller{Client: &github.Client{HTTPClient: client}},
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

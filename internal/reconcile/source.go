// Package reconcile finds work and renders its prompt on the host, so hl-agentd boots a microVM only when
// there's something to do.
package reconcile

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"text/template"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// TokenFunc mints a short-lived auth token scoped to repo when configured.
type TokenFunc func(ctx context.Context, repo string) (string, error)

// SkipFunc reports whether to pass over a work item, by its repo and label.
type SkipFunc func(repo, label string) bool

// Issue is a GitHub issue eligible for agent reconciliation.
type Issue struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	HTMLURL string   `json:"html_url"`
	Author  string   `json:"author,omitempty"`
	Labels  []string `json:"labels,omitempty"`
}

// WorkItem is one unit of actionable work discovered by a trigger Source.
type WorkItem struct {
	Repo   string
	Label  string
	Branch string
	// CheckoutExisting checks out Branch from origin instead of cutting a fresh agent/<label> branch.
	CheckoutExisting bool
	Issue            *Issue
	PR               *PullRequest
	Findings         []PRFinding
	Data             any
}

// Source finds the next WorkItem that skip doesn't pass over, or nil when no work is pending.
type Source interface {
	Next(ctx context.Context, repos []string, tokenFor TokenFunc, skip SkipFunc) (*WorkItem, error)
}

// PromptData holds the variables of an agent's prompt template.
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

// GitHubPoller finds actionable pull requests and paths.
type GitHubPoller struct {
	Client *github.Client
}

func (p *GitHubPoller) client() *github.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return &github.Client{}
}

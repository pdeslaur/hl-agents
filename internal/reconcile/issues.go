// Package reconcile polls external work sources (such as labeled GitHub
// issues) on the host so hl-agentd only boots a microVM when actionable work
// exists.
package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/template"
	"time"
)

// DefaultGitHubAPI is the GitHub REST API base URL.
const DefaultGitHubAPI = "https://api.github.com"

// Issue is a GitHub issue eligible for agent reconciliation.
type Issue struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
}

// Poller finds the next actionable issue in a repository for a given label.
type Poller interface {
	NextIssue(ctx context.Context, repo, label, token string) (*Issue, error)
}

// GitHubPoller queries the GitHub REST API for open issues with a label that
// do not yet have an open PR from their corresponding agent branch.
type GitHubPoller struct {
	APIURL     string
	HTTPClient *http.Client
}

// RunLabel returns the worktree/session label used for an issue number.
func RunLabel(number int) string {
	return fmt.Sprintf("issue-%d", number)
}

// BranchName returns the git branch created by worktree.Manager for an issue.
func BranchName(number int) string {
	return "agent/" + RunLabel(number)
}

// NextIssue returns the oldest open issue in repo with label that does not
// already have an open pull request from BranchName(issue.Number).
// It returns (nil, nil) when no actionable issue exists.
func (p *GitHubPoller) NextIssue(ctx context.Context, repo, label, token string) (*Issue, error) {
	if repo == "" || label == "" {
		return nil, fmt.Errorf("repo and label are required")
	}

	issues, err := p.listIssues(ctx, repo, label, token)
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		return nil, nil
	}

	openBranches, err := p.listOpenPRBranches(ctx, repo, token)
	if err != nil {
		return nil, err
	}

	for _, iss := range issues {
		if openBranches[BranchName(iss.Number)] {
			continue
		}
		out := iss
		return &out, nil
	}
	return nil, nil
}

func (p *GitHubPoller) listIssues(ctx context.Context, repo, label, token string) ([]Issue, error) {
	u := p.apiURL() + "/repos/" + repo + "/issues?" + url.Values{
		"labels":    {label},
		"state":     {"open"},
		"sort":      {"created"},
		"direction": {"asc"},
		"per_page":  {"30"},
	}.Encode()

	var raw []struct {
		Issue
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return nil, fmt.Errorf("list issues %s: %w", repo, err)
	}

	out := make([]Issue, 0, len(raw))
	for _, item := range raw {
		if len(item.PullRequest) > 0 && string(item.PullRequest) != "null" {
			continue
		}
		out = append(out, item.Issue)
	}
	return out, nil
}

func (p *GitHubPoller) listOpenPRBranches(ctx context.Context, repo, token string) (map[string]bool, error) {
	u := p.apiURL() + "/repos/" + repo + "/pulls?" + url.Values{
		"state":    {"open"},
		"per_page": {"100"},
	}.Encode()

	var raw []struct {
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return nil, fmt.Errorf("list open PRs %s: %w", repo, err)
	}

	branches := make(map[string]bool, len(raw))
	for _, pr := range raw {
		if pr.Head.Ref != "" {
			branches[pr.Head.Ref] = true
		}
	}
	return branches, nil
}

func (p *GitHubPoller) getJSON(ctx context.Context, u, token string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hl-agents")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("github api %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

func (p *GitHubPoller) apiURL() string {
	base := strings.TrimRight(p.APIURL, "/")
	if base == "" {
		return DefaultGitHubAPI
	}
	return base
}

// PromptData holds the template variables exposed to an agent's CUE-defined
// prompt template.
type PromptData struct {
	Agent  string
	Repo   string
	Label  string
	Branch string
	Issue  *Issue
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

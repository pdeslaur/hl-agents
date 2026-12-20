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
	"time"

	"github.com/chainguard-dev/clog"
)

// DefaultGitHubAPI is the GitHub REST API base URL.
const DefaultGitHubAPI = "https://api.github.com"

// Issue is a GitHub issue eligible for agent reconciliation.
type Issue struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	HTMLURL string   `json:"html_url"`
	Author  string   `json:"author,omitempty"`
	Labels  []string `json:"labels,omitempty"`
}

// IssueFilter selects which open GitHub issues are actionable.
type IssueFilter struct {
	// Label restricts polling to issues carrying this label when non-empty.
	Label string
	// ExcludeLabels skips any issue carrying one of these labels (case-insensitive).
	ExcludeLabels []string
	// Authors, when non-empty, restricts selection to issues authored by one
	// of these GitHub logins (case-insensitive).
	Authors []string
	// UntrustedAuthorLabel, when non-empty alongside Authors, is applied
	// host-side to open, non-excluded issues authored by users outside Authors
	// without booting a microVM.
	UntrustedAuthorLabel string
}

// GitHubIssuesSource implements Source by polling open GitHub issues matching
// Filter across the agent's configured repositories.
type GitHubIssuesSource struct {
	Filter IssueFilter
	Poller *GitHubPoller
}

// Next returns the first actionable issue across repos as a WorkItem.
func (s *GitHubIssuesSource) Next(ctx context.Context, repos []string, tokenFor TokenFunc) (*WorkItem, error) {
	log := clog.FromContext(ctx)
	poller := s.Poller
	if poller == nil {
		poller = &GitHubPoller{}
	}
	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubIssues trigger: mint token failed", "repo", repo, "err", err)
				continue
			}
		}
		iss, err := poller.NextIssue(ctx, repo, s.Filter, tok)
		if err != nil {
			log.Warn("githubIssues trigger: poll failed", "repo", repo, "err", err)
			continue
		}
		if iss == nil {
			continue
		}
		return &WorkItem{
			Repo:   repo,
			Label:  RunLabel(iss.Number),
			Branch: BranchName(iss.Number),
			Issue:  iss,
			Data:   iss,
		}, nil
	}
	return nil, nil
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

// NextIssue returns the oldest open issue in repo matching filter that does
// not already have an open pull request from BranchName(issue.Number).
// It returns (nil, nil) when no actionable issue exists.
func (p *GitHubPoller) NextIssue(ctx context.Context, repo string, filter IssueFilter, token string) (*Issue, error) {
	if repo == "" {
		return nil, fmt.Errorf("repo is required")
	}

	issues, err := p.listIssues(ctx, repo, filter, token)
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

func (p *GitHubPoller) listIssues(ctx context.Context, repo string, filter IssueFilter, token string) ([]Issue, error) {
	q := url.Values{
		"state":     {"open"},
		"sort":      {"created"},
		"direction": {"asc"},
		"per_page":  {"30"},
	}
	if filter.Label != "" {
		q.Set("labels", filter.Label)
	}
	u := p.apiURL() + "/repos/" + repo + "/issues?" + q.Encode()

	var raw []struct {
		Number      int             `json:"number"`
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		HTMLURL     string          `json:"html_url"`
		PullRequest json.RawMessage `json:"pull_request"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return nil, fmt.Errorf("list issues %s: %w", repo, err)
	}

	exclude := make(map[string]bool, len(filter.ExcludeLabels))
	for _, l := range filter.ExcludeLabels {
		exclude[strings.ToLower(l)] = true
	}
	authors := make(map[string]bool, len(filter.Authors))
	for _, a := range filter.Authors {
		authors[strings.ToLower(a)] = true
	}

	log := clog.FromContext(ctx)
	out := make([]Issue, 0, len(raw))
	for _, item := range raw {
		if len(item.PullRequest) > 0 && string(item.PullRequest) != "null" {
			continue
		}
		labels := make([]string, 0, len(item.Labels))
		excluded := false
		hasUntrustedLabel := false
		for _, l := range item.Labels {
			labels = append(labels, l.Name)
			if exclude[strings.ToLower(l.Name)] {
				excluded = true
			}
			if filter.UntrustedAuthorLabel != "" && strings.EqualFold(l.Name, filter.UntrustedAuthorLabel) {
				hasUntrustedLabel = true
			}
		}
		if excluded {
			continue
		}
		if len(authors) > 0 && !authors[strings.ToLower(item.User.Login)] {
			if filter.UntrustedAuthorLabel != "" && !hasUntrustedLabel {
				if err := p.addLabel(ctx, repo, item.Number, filter.UntrustedAuthorLabel, token); err != nil {
					log.Warn("githubIssues trigger: failed to label untrusted-author issue", "repo", repo, "issue", item.Number, "author", item.User.Login, "err", err)
				} else {
					log.Info("githubIssues trigger: labeled untrusted-author issue", "repo", repo, "issue", item.Number, "author", item.User.Login, "label", filter.UntrustedAuthorLabel)
				}
			}
			continue
		}
		out = append(out, Issue{
			Number:  item.Number,
			Title:   item.Title,
			Body:    item.Body,
			HTMLURL: item.HTMLURL,
			Author:  item.User.Login,
			Labels:  labels,
		})
	}
	return out, nil
}

func (p *GitHubPoller) addLabel(ctx context.Context, repo string, number int, label, token string) error {
	u := fmt.Sprintf("%s/repos/%s/issues/%d/labels", p.apiURL(), repo, number)
	payload, err := json.Marshal(struct {
		Labels []string `json:"labels"`
	}{Labels: []string{label}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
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

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("github api %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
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

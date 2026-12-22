package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
)

const (
	// githubPerPage is the page size requested from the GitHub REST API.
	githubPerPage = 100
	// maxIssuePages bounds how many pages of open issues or pull requests one
	// poll reads.
	maxIssuePages = 20
)

// Issue is a GitHub issue eligible for agent reconciliation.
type Issue struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	HTMLURL string   `json:"html_url"`
	Author  string   `json:"author,omitempty"`
	Labels  []string `json:"labels,omitempty"`
}

// IssueRule matches an issue when all of its non-empty fields match.
type IssueRule struct {
	Label   string
	Authors []string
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
	// Any, when non-empty, requires an issue to match at least one rule.
	Any []IssueRule
	// IncludeBlocked disables skipping issues with open blockers or open sub-issues.
	IncludeBlocked bool
}

// GitHubIssuesSource implements Source by polling open GitHub issues matching
// Filter across the agent's configured repositories.
type GitHubIssuesSource struct {
	Filter IssueFilter
	Poller *GitHubPoller
}

// Next returns the first actionable issue across repos as a WorkItem.
func (s *GitHubIssuesSource) Next(ctx context.Context, repos []string, tokenFor TokenFunc, skip SkipFunc) (*WorkItem, error) {
	log := clog.FromContext(ctx)
	poller := s.Poller
	if poller == nil {
		poller = &GitHubPoller{}
	}
	var errs []error
	polled := false
	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubIssues trigger: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		iss, err := poller.NextIssue(ctx, repo, s.Filter, tok, skip)
		if err != nil {
			log.Warn("githubIssues trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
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
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubIssues trigger: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

// GitHubPoller queries the GitHub REST API for open issues with a label that
// do not yet have an open or merged PR from their corresponding agent branch.
type GitHubPoller struct {
	Client *github.Client
}

func (p *GitHubPoller) client() *github.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return &github.Client{}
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
// not already have an open or merged pull request from BranchName(issue.Number)
// and that skip, when set, doesn't pass over. A merged PR counts even while
// GitHub still lists its issue as open, so the issue isn't worked on twice.
// It returns (nil, nil) when no actionable issue exists.
func (p *GitHubPoller) NextIssue(ctx context.Context, repo string, filter IssueFilter, token string, skip SkipFunc) (*Issue, error) {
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
		if skip != nil && skip(repo, RunLabel(iss.Number)) {
			continue
		}
		merged, err := p.mergedPR(ctx, repo, BranchName(iss.Number), token)
		if err != nil {
			return nil, err
		}
		if merged != 0 {
			clog.FromContext(ctx).Info("githubIssues trigger: skipping issue with merged agent PR",
				"repo", repo, "issue", iss.Number, "pr", merged)
			continue
		}
		out := iss
		return &out, nil
	}
	return nil, nil
}

func (p *GitHubPoller) listIssues(ctx context.Context, repo string, filter IssueFilter, token string) ([]Issue, error) {
	exclude := make(map[string]bool, len(filter.ExcludeLabels))
	for _, l := range filter.ExcludeLabels {
		exclude[strings.ToLower(l)] = true
	}
	authors := make(map[string]bool, len(filter.Authors))
	for _, a := range filter.Authors {
		authors[strings.ToLower(a)] = true
	}

	var out []Issue
	for page := 1; page <= maxIssuePages; page++ {
		q := url.Values{
			"state":     {"open"},
			"sort":      {"created"},
			"direction": {"asc"},
			"per_page":  {strconv.Itoa(githubPerPage)},
			"page":      {strconv.Itoa(page)},
		}
		if filter.Label != "" {
			q.Set("labels", filter.Label)
		}
		path := "/repos/" + repo + "/issues?" + q.Encode()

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
			SubIssuesSummary struct {
				Total     int `json:"total"`
				Completed int `json:"completed"`
			} `json:"sub_issues_summary"`
			IssueDependenciesSummary struct {
				BlockedBy int `json:"blocked_by"`
			} `json:"issue_dependencies_summary"`
		}
		if err := p.getJSON(ctx, path, token, &raw); err != nil {
			return nil, fmt.Errorf("list issues %s: %w", repo, err)
		}

		for _, item := range raw {
			if len(item.PullRequest) > 0 && string(item.PullRequest) != "null" {
				continue
			}
			if !filter.IncludeBlocked {
				if item.SubIssuesSummary.Total > item.SubIssuesSummary.Completed {
					continue
				}
				if item.IssueDependenciesSummary.BlockedBy > 0 {
					continue
				}
			}
			labels := make([]string, 0, len(item.Labels))
			excluded := false
			for _, l := range item.Labels {
				labels = append(labels, l.Name)
				if exclude[strings.ToLower(l.Name)] {
					excluded = true
				}
			}
			if excluded {
				continue
			}
			if len(authors) > 0 && !authors[strings.ToLower(item.User.Login)] {
				continue
			}
			iss := Issue{
				Number:  item.Number,
				Title:   item.Title,
				Body:    item.Body,
				HTMLURL: item.HTMLURL,
				Author:  item.User.Login,
				Labels:  labels,
			}
			if len(filter.Any) > 0 && !matchesAnyRule(iss, filter.Any) {
				continue
			}
			out = append(out, iss)
		}

		if len(raw) < githubPerPage {
			break
		}
		if page == maxIssuePages {
			clog.FromContext(ctx).Warn("githubIssues trigger: reached issue page limit, newer issues may not be checked",
				"repo", repo, "pages", maxIssuePages, "per_page", githubPerPage)
		}
	}
	return out, nil
}

func matchesAnyRule(iss Issue, rules []IssueRule) bool {
	for _, r := range rules {
		if matchesRule(iss, r) {
			return true
		}
	}
	return false
}

func matchesRule(iss Issue, r IssueRule) bool {
	if r.Label != "" {
		found := false
		for _, l := range iss.Labels {
			if strings.EqualFold(l, r.Label) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(r.Authors) > 0 {
		found := false
		for _, a := range r.Authors {
			if strings.EqualFold(iss.Author, a) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (p *GitHubPoller) listOpenPRBranches(ctx context.Context, repo, token string) (map[string]bool, error) {
	branches := make(map[string]bool)
	for page := 1; page <= maxIssuePages; page++ {
		path := "/repos/" + repo + "/pulls?" + url.Values{
			"state":    {"open"},
			"per_page": {strconv.Itoa(githubPerPage)},
			"page":     {strconv.Itoa(page)},
		}.Encode()

		var raw []struct {
			Head struct {
				Ref string `json:"ref"`
			} `json:"head"`
		}
		if err := p.getJSON(ctx, path, token, &raw); err != nil {
			return nil, fmt.Errorf("list open PRs %s: %w", repo, err)
		}

		for _, pr := range raw {
			if pr.Head.Ref != "" {
				branches[pr.Head.Ref] = true
			}
		}
		if len(raw) < githubPerPage {
			break
		}
		if page == maxIssuePages {
			clog.FromContext(ctx).Warn("githubIssues trigger: reached open PR page limit, older open PRs may not be checked",
				"repo", repo, "pages", maxIssuePages, "per_page", githubPerPage)
		}
	}
	return branches, nil
}

// mergedPR returns the number of a merged pull request from branch in repo,
// or 0 if there is none. It only lists closed PRs whose head is branch, so the
// cost is one small request per candidate issue.
func (p *GitHubPoller) mergedPR(ctx context.Context, repo, branch, token string) (int, error) {
	owner, _, _ := strings.Cut(repo, "/")
	path := "/repos/" + repo + "/pulls?" + url.Values{
		"state":    {"closed"},
		"head":     {owner + ":" + branch},
		"per_page": {"100"},
	}.Encode()

	var raw []struct {
		Number   int     `json:"number"`
		MergedAt *string `json:"merged_at"`
	}
	if err := p.getJSON(ctx, path, token, &raw); err != nil {
		return 0, fmt.Errorf("list closed PRs %s %s: %w", repo, branch, err)
	}
	for _, pr := range raw {
		if pr.MergedAt != nil && *pr.MergedAt != "" {
			return pr.Number, nil
		}
	}
	return 0, nil
}

func (p *GitHubPoller) getJSON(ctx context.Context, path, token string, dst any) error {
	err := p.client().Do(ctx, http.MethodGet, path, token, nil, dst)
	if err != nil {
		var statusErr *github.StatusError
		if errors.As(err, &statusErr) {
			return fmt.Errorf("github api %s: %s", statusErr.Status, statusErr.Body)
		}
		return err
	}
	return nil
}

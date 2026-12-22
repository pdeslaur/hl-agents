package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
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
	// Authors, when non-empty, restricts selection to issues by these GitHub logins (case-insensitive).
	Authors []string
	// Any, when non-empty, requires an issue to match at least one rule.
	Any []IssueRule
	// IncludeBlocked disables skipping issues with open blockers or open sub-issues.
	IncludeBlocked bool
}

// GitHubIssuesSource implements Source with the open GitHub issues that match Filter.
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

// GitHubPoller finds actionable issues, pull requests and paths.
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

// IssueOfBranch returns the number of the issue whose BranchName is branch, or 0 when it's another kind of branch.
func IssueOfBranch(branch string) int {
	number, err := strconv.Atoi(branch[strings.LastIndex(branch, "-")+1:])
	if err != nil || BranchName(number) != branch {
		return 0
	}
	return number
}

// NextIssue returns the oldest open issue in repo that matches filter, that skip doesn't pass over, and that has
// no open or merged pull request from its BranchName, or nil when there's none. A merged one counts even while
// GitHub still lists its issue as open, so the issue isn't worked on twice.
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

	listed, err := p.client().ListOldestOpenIssues(ctx, token, repo, filter.Label)
	if err != nil {
		return nil, err
	}
	var out []Issue
	for _, item := range listed {
		if !filter.IncludeBlocked && (item.SubIssues > item.CompletedSubIssues || item.OpenBlockers > 0) {
			continue
		}
		if slices.ContainsFunc(item.Labels, func(l string) bool { return exclude[strings.ToLower(l)] }) {
			continue
		}
		if len(authors) > 0 && !authors[strings.ToLower(item.Author)] {
			continue
		}
		iss := Issue{
			Number:  item.Number,
			Title:   item.Title,
			Body:    item.Body,
			HTMLURL: item.HTMLURL,
			Author:  item.Author,
			Labels:  item.Labels,
		}
		if len(filter.Any) > 0 && !matchesAnyRule(iss, filter.Any) {
			continue
		}
		out = append(out, iss)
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
	prs, err := p.client().ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open"})
	if err != nil {
		return nil, err
	}
	branches := make(map[string]bool, len(prs))
	for _, pr := range prs {
		branches[pr.Head.Ref] = true
	}
	return branches, nil
}

// mergedPR returns the number of a merged pull request from branch, or 0. It lists only that branch's closed
// pull requests, so it costs one small request per candidate issue.
func (p *GitHubPoller) mergedPR(ctx context.Context, repo, branch, token string) (int, error) {
	prs, err := p.client().ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "closed", Branch: branch})
	if err != nil {
		return 0, err
	}
	for _, pr := range prs {
		if pr.Merged {
			return pr.Number, nil
		}
	}
	return 0, nil
}

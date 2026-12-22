// Package githubissues finds the open GitHub issues that agents work on. It
// posts the question an agent asked on its issue, and reads the answer back
// from the issue's comments.
//
// The agent asks with the tool in the askquestion package. What it wrote is
// untrusted: it's sanitized to neutralize what could notify people or hide
// text before the question is posted.
package githubissues

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// Rule matches an issue when all of its non-empty fields match.
type Rule struct {
	Label   string
	Authors []string
}

// Filter selects which open GitHub issues are actionable.
type Filter struct {
	// Label restricts polling to issues carrying this label when non-empty.
	Label string
	// ExcludeLabels skips any issue carrying one of these labels (case-insensitive).
	ExcludeLabels []string
	// Authors, when non-empty, restricts selection to issues by these GitHub logins (case-insensitive).
	Authors []string
	// Any, when non-empty, requires an issue to match at least one rule.
	Any []Rule
	// IncludeBlocked disables skipping issues with open blockers or open sub-issues.
	IncludeBlocked bool
}

// Source implements reconcile.Source with the open GitHub issues that match Filter.
type Source struct {
	Filter Filter
	Client *github.Client

	// questions is nil when agent can't ask any.
	questions *Questions
	agentName string
	agent     fleet.Agent
	// hooks returns the Hooks of a run on an issue.
	hooks func(repo string, issue int) reconcile.Hooks
}

// New returns the Source that t configures.
func New(t *fleet.GitHubIssuesTrigger, client *github.Client) *Source {
	anyRules := make([]Rule, 0, len(t.Any))
	for _, r := range t.Any {
		anyRules = append(anyRules, Rule{Label: r.Label, Authors: r.Authors})
	}
	return &Source{
		Filter: Filter{
			Label:          t.Label,
			ExcludeLabels:  t.ExcludeLabels,
			Authors:        t.Authors,
			Any:            anyRules,
			IncludeBlocked: t.IncludeBlocked,
		},
		Client: client,
	}
}

// Next returns the first actionable issue across repos as a reconcile.WorkItem. It first looks for answers to the
// agent's questions: an issue that was just answered goes first, and one with an open question is passed over.
func (s *Source) Next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if s.questions == nil {
		return s.next(ctx, repos, tokenFor, skip)
	}
	// Before the issues are listed: an answer changes the issue's body, and resets the attempts that skip reads.
	answered := s.questions.sweep(ctx, s.agentName, s.agent)
	skipOpen := func(repo, label string) bool {
		return s.questions.isOpen(ctx, s.agentName, repo, label) || skip != nil && skip(repo, label)
	}
	if len(answered) > 0 {
		item, err := s.next(ctx, repos, tokenFor, func(repo, label string) bool {
			return !answered[repo+" "+label] || skipOpen(repo, label)
		})
		if item != nil || err != nil {
			return item, err
		}
	}
	return s.next(ctx, repos, tokenFor, skipOpen)
}

func (s *Source) next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	log := clog.FromContext(ctx)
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
		iss, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubIssues trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if iss == nil {
			continue
		}
		item := &reconcile.WorkItem{
			Repo:   repo,
			Label:  RunLabel(iss.Number),
			Branch: BranchName(iss.Number),
			Issue:  iss,
			Data:   iss,
		}
		if s.hooks != nil {
			item.Hooks = s.hooks(repo, iss.Number)
		}
		return item, nil
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubIssues trigger: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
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

// nextInRepo returns the oldest open issue in repo that matches s.Filter, that skip doesn't pass over, and that has
// no open or merged pull request from its BranchName, or nil when there's none. A merged one counts even while
// GitHub still lists its issue as open, so the issue isn't worked on twice.
func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.Issue, error) {
	if repo == "" {
		return nil, fmt.Errorf("repo is required")
	}

	issues, err := s.listIssues(ctx, repo, token)
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		return nil, nil
	}

	openBranches, err := s.listOpenPRBranches(ctx, repo, token)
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
		merged, err := s.mergedPR(ctx, repo, BranchName(iss.Number), token)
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

func (s *Source) listIssues(ctx context.Context, repo, token string) ([]reconcile.Issue, error) {
	exclude := make(map[string]bool, len(s.Filter.ExcludeLabels))
	for _, l := range s.Filter.ExcludeLabels {
		exclude[strings.ToLower(l)] = true
	}
	authors := make(map[string]bool, len(s.Filter.Authors))
	for _, a := range s.Filter.Authors {
		authors[strings.ToLower(a)] = true
	}

	listed, err := s.Client.ListOldestOpenIssues(ctx, token, repo, s.Filter.Label)
	if err != nil {
		return nil, err
	}
	var out []reconcile.Issue
	for _, item := range listed {
		if !s.Filter.IncludeBlocked && (item.SubIssues > item.CompletedSubIssues || item.OpenBlockers > 0) {
			continue
		}
		if slices.ContainsFunc(item.Labels, func(l string) bool { return exclude[strings.ToLower(l)] }) {
			continue
		}
		if len(authors) > 0 && !authors[strings.ToLower(item.Author)] {
			continue
		}
		iss := reconcile.Issue{
			Number:  item.Number,
			Title:   item.Title,
			Body:    item.Body,
			HTMLURL: item.HTMLURL,
			Author:  item.Author,
			Labels:  item.Labels,
		}
		if len(s.Filter.Any) > 0 && !matchesAnyRule(iss, s.Filter.Any) {
			continue
		}
		out = append(out, iss)
	}
	return out, nil
}

func matchesAnyRule(iss reconcile.Issue, rules []Rule) bool {
	for _, r := range rules {
		if matchesRule(iss, r) {
			return true
		}
	}
	return false
}

func matchesRule(iss reconcile.Issue, r Rule) bool {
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

func (s *Source) listOpenPRBranches(ctx context.Context, repo, token string) (map[string]bool, error) {
	prs, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open"})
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
func (s *Source) mergedPR(ctx context.Context, repo, branch, token string) (int, error) {
	prs, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "closed", Branch: branch})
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

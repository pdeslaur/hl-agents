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
		return s.workItem(repo, iss), nil
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubIssues trigger: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

func (s *Source) workItem(repo string, iss *reconcile.Issue) *reconcile.WorkItem {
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
	return item
}

// Resolver returns the Resolver for the issues in repos. It also records the answer to the agent's question on an
// issue, and an issue with an open question needs no work. Don't look up an issue while the agent has a run on it: a
// question that the run is posting could be posted twice.
func (s *Source) Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver {
	return reconcile.NewResolver(repos, tokenFor, s.resolve)
}

func (s *Source) resolve(ctx context.Context, repo, token, label string) (*reconcile.WorkItem, error) {
	number := IssueOfBranch("agent/" + label)
	if number == 0 {
		return nil, fmt.Errorf("%q is not the label of an issue: %w", label, reconcile.ErrNotAKey)
	}
	if s.questions != nil {
		// Before the issue is read: an answer changes its body.
		if q, ok := s.questions.Store.Get(repo, number); ok && q.Agent == s.agentName {
			if _, err := s.questions.sweepOne(ctx, s.agentName, s.agent, q); err != nil {
				return nil, fmt.Errorf("check question: %w", err)
			}
		}
		if s.questions.isOpen(ctx, s.agentName, repo, label) {
			return nil, nil
		}
	}

	got, err := s.Client.GetIssue(ctx, token, repo, number)
	if errors.Is(err, github.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// GitHub redirects a transferred issue to the one in its new repository.
	if got.Number != number || got.State != "open" || got.IsPullRequest || !s.Filter.hasLabel(got) {
		return nil, nil
	}
	iss := s.Filter.match(got)
	if iss == nil {
		return nil, nil
	}
	openBranches, err := s.listOpenPRBranches(ctx, repo, token)
	if err != nil {
		return nil, err
	}
	if openBranches[BranchName(number)] {
		return nil, nil
	}
	merged, err := s.hasMergedPR(ctx, repo, number, token)
	if merged || err != nil {
		return nil, err
	}
	return s.workItem(repo, iss), nil
}

// Kinds implements reconcile.Matcher.
func (s *Source) Kinds() reconcile.ItemKinds {
	return reconcile.ItemKinds{Issues: true, PullRequests: true}
}

// Match implements reconcile.Matcher. It leaves out issues with an open pull request, or an open question of the agent.
func (s *Source) Match(repo string, items reconcile.Items) ([]string, error) {
	openBranches := headBranches(items.PullRequests)
	var keys []string
	for _, item := range items.Issues {
		if openBranches[BranchName(item.Number)] || !s.Filter.hasLabel(item) || s.Filter.match(item) == nil {
			continue
		}
		if s.questions != nil {
			if q, ok := s.questions.Store.Get(repo, item.Number); ok && q.Agent == s.agentName {
				continue
			}
		}
		keys = append(keys, reconcile.ItemKey(repo, RunLabel(item.Number)))
	}
	return keys, nil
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
		merged, err := s.hasMergedPR(ctx, repo, iss.Number, token)
		if err != nil {
			return nil, err
		}
		if merged {
			continue
		}
		out := iss
		return &out, nil
	}
	return nil, nil
}

func (s *Source) listIssues(ctx context.Context, repo, token string) ([]reconcile.Issue, error) {
	listed, err := s.Client.ListOldestOpenIssues(ctx, token, repo, s.Filter.Label)
	if err != nil {
		return nil, err
	}
	var out []reconcile.Issue
	for _, item := range listed {
		if iss := s.Filter.match(item); iss != nil {
			out = append(out, *iss)
		}
	}
	return out, nil
}

// hasLabel reports whether item has f.Label. A list that GitHub filtered by it doesn't need this.
func (f Filter) hasLabel(item github.Issue) bool {
	if f.Label == "" {
		return true
	}
	// As in a list's query, a comma separates labels that are all required.
	for want := range strings.SplitSeq(f.Label, ",") {
		if !containsFold(item.Labels, want) {
			return false
		}
	}
	return true
}

// match returns item as a reconcile.Issue, or nil when it doesn't match f. It doesn't check f.Label.
func (f Filter) match(item github.Issue) *reconcile.Issue {
	if !f.IncludeBlocked && (item.SubIssues > item.CompletedSubIssues || item.OpenBlockers > 0) {
		return nil
	}
	if slices.ContainsFunc(f.ExcludeLabels, func(l string) bool { return containsFold(item.Labels, l) }) {
		return nil
	}
	if len(f.Authors) > 0 && !containsFold(f.Authors, item.Author) {
		return nil
	}
	iss := reconcile.Issue{
		Number:  item.Number,
		Title:   item.Title,
		Body:    item.Body,
		HTMLURL: item.HTMLURL,
		Author:  item.Author,
		Labels:  item.Labels,
	}
	if len(f.Any) > 0 && !matchesAnyRule(iss, f.Any) {
		return nil
	}
	return &iss
}

func containsFold(list []string, want string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, want) })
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
	return headBranches(prs), nil
}

func headBranches(prs []github.PullRequest) map[string]bool {
	branches := make(map[string]bool, len(prs))
	for _, pr := range prs {
		branches[pr.Head.Ref] = true
	}
	return branches
}

// hasMergedPR reports whether issue has a merged pull request from its BranchName. It lists only that branch's closed
// pull requests, so it costs one small request per candidate issue.
func (s *Source) hasMergedPR(ctx context.Context, repo string, issue int, token string) (bool, error) {
	prs, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "closed", Branch: BranchName(issue)})
	if err != nil {
		return false, err
	}
	for _, pr := range prs {
		if pr.Merged {
			clog.FromContext(ctx).Info("githubIssues trigger: skipping issue with merged agent PR",
				"repo", repo, "issue", issue, "pr", pr.Number)
			return true, nil
		}
	}
	return false, nil
}

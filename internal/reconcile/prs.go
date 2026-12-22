package reconcile

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// DefaultMaxPRCommits is the default non-merge commit cap for githubPRs.
const DefaultMaxPRCommits = 5

// PRFinding kinds.
const (
	PRFindingCIFailure     = "ci_failure"
	PRFindingMergeConflict = "merge_conflict"
	PRFindingReviewThread  = "review_thread"
	PRFindingComment       = "comment"
)

// Bounds on untrusted CI check text before it reaches an agent prompt.
const (
	MaxCheckNameBytes    = 256
	MaxCheckSummaryBytes = 2048
	MaxCheckOutputBytes  = 8192
	MaxPRFindings        = 20
)

// PullRequest is an open GitHub pull request eligible for agent reconciliation.
type PullRequest struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	HTMLURL string   `json:"html_url"`
	Author  string   `json:"author,omitempty"`
	Labels  []string `json:"labels,omitempty"`
	HeadRef string   `json:"head_ref"`
	HeadSHA string   `json:"head_sha"`
	BaseRef string   `json:"base_ref"`
	Draft   bool     `json:"draft,omitempty"`
}

// PRFinding is one actionable problem on an open pull request. Name, Summary and Output are untrusted text,
// bounded in length and wrapped in <untrusted-content> tags.
type PRFinding struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Output     string `json:"output,omitempty"`
	DetailsURL string `json:"details_url,omitempty"`
}

// PRWork is the trigger data exposed as .Data for a githubPRs work item.
type PRWork struct {
	PR       *PullRequest `json:"pr"`
	Findings []PRFinding  `json:"findings"`
}

// PRFilter selects which open GitHub pull requests are actionable.
type PRFilter struct {
	// BranchPrefix restricts polling to PRs whose head ref has this prefix.
	BranchPrefix string
	// Label restricts polling to PRs carrying this label (case-insensitive).
	Label string
	// ExcludeLabels skips any PR carrying one of these labels (case-insensitive).
	ExcludeLabels []string
	// Authors, when non-empty, restricts selection to PRs by these GitHub logins (case-insensitive).
	Authors []string
	// SkipAssigned skips PRs that have one or more assignees.
	SkipAssigned bool
	// MaxCommits skips PRs with at least this many non-merge commits, DefaultMaxPRCommits when it's zero.
	MaxCommits int
	// IncludeCI reports failed CI check runs as findings.
	IncludeCI bool
	// IncludeConflicts reports merge conflicts as findings.
	IncludeConflicts bool
	// IncludeReviews reports unresolved review threads from trusted reviewers as findings.
	IncludeReviews bool
	// IncludeComments reports trusted PR conversation comments posted after the last push as findings.
	IncludeComments bool
	// Reviewers are the trusted GitHub logins (case-insensitive). When empty, the OWNER, MEMBER and
	// COLLABORATOR associations are trusted.
	Reviewers []string
}

// PRRunLabel returns the worktree/session/attempt label for a pull request number.
func PRRunLabel(number int) string {
	return fmt.Sprintf("pr-%d", number)
}

// GitHubPRsSource implements Source with the open non-fork pull requests that have actionable findings.
type GitHubPRsSource struct {
	Filter PRFilter
	Poller *GitHubPoller
}

// Next returns the first actionable pull request across repos, or nil when there's none.
func (s *GitHubPRsSource) Next(ctx context.Context, repos []string, tokenFor TokenFunc, skip SkipFunc) (*WorkItem, error) {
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
				log.Warn("githubPRs trigger: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		pr, findings, err := poller.NextPR(ctx, repo, s.Filter, tok, skip)
		if err != nil {
			log.Warn("githubPRs trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if pr == nil {
			continue
		}
		return &WorkItem{
			Repo:             repo,
			Label:            PRRunLabel(pr.Number),
			Branch:           pr.HeadRef,
			CheckoutExisting: true,
			PR:               pr,
			Findings:         findings,
			Data: &PRWork{
				PR:       pr,
				Findings: findings,
			},
		}, nil
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubPRs trigger: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

// NextPR returns the oldest open non-fork pull request in repo that matches filter and has findings, or nil.
// It passes over one whose mergeability is unknown or whose CI checks are pending.
func (p *GitHubPoller) NextPR(ctx context.Context, repo string, filter PRFilter, token string, skip SkipFunc) (*PullRequest, []PRFinding, error) {
	if repo == "" {
		return nil, nil, fmt.Errorf("repo is required")
	}
	maxCommits := filter.MaxCommits
	if maxCommits <= 0 {
		maxCommits = DefaultMaxPRCommits
	}

	rawPRs, err := p.client().ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open", OldestFirst: true})
	if err != nil {
		return nil, nil, err
	}
	if len(rawPRs) == 0 {
		return nil, nil, nil
	}

	exclude := make(map[string]bool, len(filter.ExcludeLabels))
	for _, l := range filter.ExcludeLabels {
		exclude[strings.ToLower(l)] = true
	}
	authors := make(map[string]bool, len(filter.Authors))
	for _, a := range filter.Authors {
		authors[strings.ToLower(a)] = true
	}

	for _, item := range rawPRs {
		// Never run on fork PRs or deleted head repos.
		if !isSameRepoPR(repo, item.Head, item.Base) {
			continue
		}
		if item.Head.Ref == "" || item.Head.SHA == "" {
			continue
		}
		if filter.BranchPrefix != "" && !strings.HasPrefix(item.Head.Ref, filter.BranchPrefix) {
			continue
		}
		if filter.SkipAssigned && item.Assignees > 0 {
			continue
		}

		hasRequired := filter.Label == ""
		excluded := false
		for _, l := range item.Labels {
			if exclude[strings.ToLower(l)] {
				excluded = true
			}
			if !hasRequired && strings.EqualFold(l, filter.Label) {
				hasRequired = true
			}
		}
		if excluded || !hasRequired {
			continue
		}
		if len(authors) > 0 && !authors[strings.ToLower(item.Author)] {
			continue
		}
		if skip != nil && skip(repo, PRRunLabel(item.Number)) {
			continue
		}

		detail, err := p.client().GetPullRequest(ctx, token, repo, item.Number)
		if err != nil {
			return nil, nil, err
		}
		// Defense-in-depth fork check on the full PR response.
		if !isSameRepoPR(repo, detail.Head, detail.Base) {
			continue
		}
		if detail.Mergeable == nil || strings.EqualFold(detail.MergeableState, "unknown") {
			// GitHub is still computing mergeability; wait for the next poll.
			continue
		}

		nonMergeCommits, lastCommit, err := p.inspectPRCommits(ctx, repo, item.Number, token)
		if err != nil {
			return nil, nil, err
		}
		if nonMergeCommits >= maxCommits {
			continue
		}

		headRef := detail.Head.Ref
		if headRef == "" {
			headRef = item.Head.Ref
		}
		headSHA := detail.Head.SHA
		if headSHA == "" {
			headSHA = item.Head.SHA
		}
		baseRef := detail.Base.Ref
		if baseRef == "" {
			baseRef = item.Base.Ref
		}

		var findings []PRFinding
		if filter.IncludeConflicts {
			if !*detail.Mergeable || strings.EqualFold(detail.MergeableState, "dirty") {
				findings = append(findings, PRFinding{
					Kind:    PRFindingMergeConflict,
					Name:    "merge-conflict",
					Summary: fmt.Sprintf("Branch %s has merge conflicts with %s.", headRef, baseRef),
				})
			}
		}

		if filter.IncludeCI {
			ciFindings, pending, err := p.failedCheckRuns(ctx, repo, headSHA, token)
			if err != nil {
				return nil, nil, err
			}
			if pending {
				// CI is still running; wait for the next poll.
				continue
			}
			findings = append(findings, ciFindings...)
		}

		if filter.IncludeReviews && len(findings) < MaxPRFindings {
			reviewFindings, err := p.unresolvedReviewThreads(ctx, repo, item.Number, filter.Reviewers, MaxPRFindings-len(findings), token)
			if err != nil {
				return nil, nil, err
			}
			findings = append(findings, reviewFindings...)
		}

		if filter.IncludeComments && len(findings) < MaxPRFindings {
			commentFindings, err := p.recentPRComments(ctx, repo, item.Number, lastCommit, filter.Reviewers, MaxPRFindings-len(findings), token)
			if err != nil {
				return nil, nil, err
			}
			findings = append(findings, commentFindings...)
		}

		if len(findings) == 0 {
			continue
		}

		if !filter.IncludeCI {
			_, pending, err := p.failedCheckRuns(ctx, repo, headSHA, token)
			if err != nil {
				return nil, nil, err
			}
			if pending {
				continue
			}
		}

		pr := &PullRequest{
			Number:  item.Number,
			Title:   item.Title,
			Body:    item.Body,
			HTMLURL: item.HTMLURL,
			Author:  item.Author,
			Labels:  item.Labels,
			HeadRef: headRef,
			HeadSHA: headSHA,
			BaseRef: baseRef,
			Draft:   item.Draft,
		}
		return pr, findings, nil
	}

	return nil, nil, nil
}

func isSameRepoPR(repo string, head, base github.BranchRef) bool {
	if !strings.EqualFold(head.Repo, repo) {
		return false
	}
	return base.Repo == "" || strings.EqualFold(head.Repo, base.Repo)
}

func (p *GitHubPoller) inspectPRCommits(ctx context.Context, repo string, number int, token string) (int, time.Time, error) {
	commits, err := p.client().ListPullRequestCommits(ctx, token, repo, number)
	if err != nil {
		return 0, time.Time{}, err
	}
	count := 0
	for _, c := range commits {
		if c.Parents <= 1 {
			count++
		}
	}
	var lastCommit time.Time
	if len(commits) > 0 {
		lastCommit = commits[len(commits)-1].CommittedAt
	}
	return count, lastCommit, nil
}

func (p *GitHubPoller) failedCheckRuns(ctx context.Context, repo, sha, token string) ([]PRFinding, bool, error) {
	runs, err := p.client().ListCheckRuns(ctx, token, repo, sha)
	if err != nil {
		return nil, false, err
	}

	for _, cr := range runs {
		if !strings.EqualFold(cr.Status, "completed") {
			return nil, true, nil
		}
	}

	var findings []PRFinding
	for _, cr := range runs {
		conclusion := strings.ToLower(cr.Conclusion)
		switch conclusion {
		case "failure", "timed_out", "cancelled", "action_required":
		default:
			continue
		}
		if len(findings) >= MaxPRFindings {
			break
		}

		summaryText := strings.TrimSpace(cr.Title)
		if s := strings.TrimSpace(cr.Summary); s != "" {
			if summaryText != "" {
				summaryText += "\n\n" + s
			} else {
				summaryText = s
			}
		}

		detailsURL := untrusted.URL(cr.HTMLURL)
		if detailsURL == "" {
			detailsURL = untrusted.URL(cr.DetailsURL)
		}

		findings = append(findings, PRFinding{
			Kind:       PRFindingCIFailure,
			Name:       untrusted.Wrap(cr.Name, MaxCheckNameBytes),
			Conclusion: conclusion,
			Summary:    untrusted.Wrap(summaryText, MaxCheckSummaryBytes),
			Output:     untrusted.Wrap(cr.Text, MaxCheckOutputBytes),
			DetailsURL: detailsURL,
		})
	}
	return findings, false, nil
}

func (p *GitHubPoller) unresolvedReviewThreads(ctx context.Context, repo string, number int, reviewers []string, limit int, token string) ([]PRFinding, error) {
	if limit <= 0 {
		return nil, nil
	}
	threads, err := p.client().ListReviewThreads(ctx, token, repo, number)
	if err != nil {
		return nil, err
	}

	reviewerSet := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		reviewerSet[strings.ToLower(r)] = true
	}

	var findings []PRFinding
	for _, th := range threads {
		if len(findings) >= limit {
			break
		}
		if th.Resolved || len(th.Comments) == 0 {
			continue
		}
		last := th.Comments[len(th.Comments)-1]
		if !isTrustedReviewer(last.Author, last.AuthorType, last.AuthorAssociation, reviewerSet) {
			continue
		}

		loc := strings.TrimSpace(th.Path)
		if loc != "" && th.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, th.Line)
		}
		if loc == "" {
			loc = "review-thread"
		}

		lastText := formatReviewComment(last)
		summary := untrusted.Wrap(lastText, MaxCheckSummaryBytes)
		var output string
		if len(th.Comments) > 1 || len(lastText) > MaxCheckSummaryBytes {
			parts := make([]string, 0, len(th.Comments))
			for _, c := range th.Comments {
				if s := formatReviewComment(c); s != "" {
					parts = append(parts, s)
				}
			}
			output = untrusted.Wrap(strings.Join(parts, "\n\n"), MaxCheckOutputBytes)
		}

		findings = append(findings, PRFinding{
			Kind:       PRFindingReviewThread,
			Name:       untrusted.Wrap(loc, MaxCheckNameBytes),
			Summary:    summary,
			Output:     output,
			DetailsURL: untrusted.URL(last.HTMLURL),
		})
	}
	return findings, nil
}

func isTrustedReviewer(login, authorType, association string, reviewers map[string]bool) bool {
	if login == "" {
		return false
	}
	if strings.EqualFold(authorType, "Bot") {
		return false
	}
	if len(reviewers) > 0 {
		return reviewers[strings.ToLower(login)]
	}
	switch strings.ToUpper(association) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

// prMentionRe matches an @mention of a user or team, but not foo@example.com or pkg@v1.
var prMentionRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])@[A-Za-z0-9]`)

func hasMention(body string) bool {
	return prMentionRe.MatchString(body)
}

func (p *GitHubPoller) recentPRComments(ctx context.Context, repo string, number int, since time.Time, reviewers []string, limit int, token string) ([]PRFinding, error) {
	if limit <= 0 || since.IsZero() {
		return nil, nil
	}
	comments, err := p.client().ListComments(ctx, token, repo, number, since)
	if err != nil {
		return nil, err
	}

	reviewerSet := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		reviewerSet[strings.ToLower(r)] = true
	}

	var findings []PRFinding
	for _, c := range comments {
		if len(findings) >= limit {
			break
		}
		if !c.CreatedAt.After(since) {
			continue
		}
		if !isTrustedReviewer(c.Author, c.AuthorType, c.AuthorAssociation, reviewerSet) {
			continue
		}
		if hasMention(c.Body) {
			continue
		}
		body := untrusted.Sanitize(c.Body)
		if body == "" {
			continue
		}
		text := c.Author + ": " + body
		summary := untrusted.Wrap(text, MaxCheckSummaryBytes)
		var output string
		if len(text) > MaxCheckSummaryBytes {
			output = untrusted.Wrap(text, MaxCheckOutputBytes)
		}
		findings = append(findings, PRFinding{
			Kind:       PRFindingComment,
			Name:       untrusted.Wrap(c.Author, MaxCheckNameBytes),
			Summary:    summary,
			Output:     output,
			DetailsURL: untrusted.URL(c.HTMLURL),
		})
	}
	return findings, nil
}

func formatReviewComment(c github.ReviewComment) string {
	author := c.Author
	if author == "" {
		author = "unknown"
	}
	body := untrusted.Sanitize(c.Body)
	if body == "" {
		return author + ":"
	}
	return author + ": " + body
}

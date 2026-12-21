package reconcile

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/chainguard-dev/clog"
	"github.com/pdeslaur/hl-agents/internal/question"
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

// PRFinding describes one actionable problem on an open pull request.
// Untrusted CI check, review thread, and comment text in Name, Summary, and
// Output is bounded in length and wrapped in <untrusted-content>...</untrusted-content>.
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
	// Authors, when non-empty, restricts selection to PRs opened by one of
	// these GitHub logins (case-insensitive).
	Authors []string
	// SkipAssigned skips PRs that have one or more assignees.
	SkipAssigned bool
	// MaxCommits skips PRs with at least this many non-merge commits.
	// Zero defaults to DefaultMaxPRCommits.
	MaxCommits int
	// IncludeCI reports failed CI check runs as findings.
	IncludeCI bool
	// IncludeConflicts reports merge conflicts as findings.
	IncludeConflicts bool
	// IncludeReviews reports unresolved review threads from trusted reviewers
	// as findings.
	IncludeReviews bool
	// IncludeComments reports trusted PR conversation comments posted after
	// the last push as findings.
	IncludeComments bool
	// Reviewers, when non-empty, restricts trusted reviewers to these GitHub
	// logins (case-insensitive). When empty, OWNER, MEMBER, and COLLABORATOR
	// associations are trusted.
	Reviewers []string
}

// PRRunLabel returns the worktree/session/attempt label for a pull request number.
func PRRunLabel(number int) string {
	return fmt.Sprintf("pr-%d", number)
}

// GitHubPRsSource implements Source by polling open pull requests across the
// agent's configured repositories and returning a WorkItem only when a non-fork
// PR has failed CI checks, merge conflicts, or unresolved review threads from
// trusted reviewers.
type GitHubPRsSource struct {
	Filter PRFilter
	Poller *GitHubPoller
}

// Next returns the first actionable pull request across repos as a WorkItem,
// or (nil, nil) when no PR has actionable findings.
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

type prListItem struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	Draft   bool   `json:"draft"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
	Head prRef `json:"head"`
	Base prRef `json:"base"`
}

type prRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type prDetail struct {
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Head           prRef  `json:"head"`
	Base           prRef  `json:"base"`
}

// NextPR returns the oldest open non-fork pull request in repo matching filter
// that has actionable findings (failed CI checks, merge conflicts, or
// unresolved review threads from trusted reviewers), whose mergeability is
// known and whose CI checks are not pending.
// It returns (nil, nil, nil) when no actionable pull request exists.
func (p *GitHubPoller) NextPR(ctx context.Context, repo string, filter PRFilter, token string, skip SkipFunc) (*PullRequest, []PRFinding, error) {
	if repo == "" {
		return nil, nil, fmt.Errorf("repo is required")
	}
	maxCommits := filter.MaxCommits
	if maxCommits <= 0 {
		maxCommits = DefaultMaxPRCommits
	}

	rawPRs, err := p.listOpenPRs(ctx, repo, token)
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
		if filter.SkipAssigned && len(item.Assignees) > 0 {
			continue
		}

		labels := make([]string, 0, len(item.Labels))
		hasRequired := filter.Label == ""
		excluded := false
		for _, l := range item.Labels {
			labels = append(labels, l.Name)
			if exclude[strings.ToLower(l.Name)] {
				excluded = true
			}
			if !hasRequired && strings.EqualFold(l.Name, filter.Label) {
				hasRequired = true
			}
		}
		if excluded || !hasRequired {
			continue
		}
		if len(authors) > 0 && !authors[strings.ToLower(item.User.Login)] {
			continue
		}
		if skip != nil && skip(repo, PRRunLabel(item.Number)) {
			continue
		}

		detail, err := p.getPR(ctx, repo, item.Number, token)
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

		pr := &PullRequest{
			Number:  item.Number,
			Title:   item.Title,
			Body:    item.Body,
			HTMLURL: item.HTMLURL,
			Author:  item.User.Login,
			Labels:  labels,
			HeadRef: headRef,
			HeadSHA: headSHA,
			BaseRef: baseRef,
			Draft:   item.Draft,
		}
		return pr, findings, nil
	}

	return nil, nil, nil
}

func isSameRepoPR(repo string, head, base prRef) bool {
	if head.Repo == nil || head.Repo.FullName == "" {
		return false
	}
	if !strings.EqualFold(head.Repo.FullName, repo) {
		return false
	}
	if base.Repo != nil && base.Repo.FullName != "" && !strings.EqualFold(head.Repo.FullName, base.Repo.FullName) {
		return false
	}
	return true
}

func (p *GitHubPoller) listOpenPRs(ctx context.Context, repo, token string) ([]prListItem, error) {
	u := p.apiURL() + "/repos/" + repo + "/pulls?" + url.Values{
		"state":     {"open"},
		"sort":      {"created"},
		"direction": {"asc"},
		"per_page":  {"100"},
	}.Encode()

	var raw []prListItem
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return nil, fmt.Errorf("list open PRs %s: %w", repo, err)
	}
	return raw, nil
}

func (p *GitHubPoller) getPR(ctx context.Context, repo string, number int, token string) (*prDetail, error) {
	u := fmt.Sprintf("%s/repos/%s/pulls/%d", p.apiURL(), repo, number)
	var detail prDetail
	if err := p.getJSON(ctx, u, token, &detail); err != nil {
		return nil, fmt.Errorf("get PR %s#%d: %w", repo, number, err)
	}
	return &detail, nil
}

func (p *GitHubPoller) inspectPRCommits(ctx context.Context, repo string, number int, token string) (int, time.Time, error) {
	u := fmt.Sprintf("%s/repos/%s/pulls/%d/commits?per_page=100", p.apiURL(), repo, number)
	var commits []struct {
		Commit struct {
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := p.getJSON(ctx, u, token, &commits); err != nil {
		return 0, time.Time{}, fmt.Errorf("list PR commits %s#%d: %w", repo, number, err)
	}
	count := 0
	for _, c := range commits {
		if len(c.Parents) <= 1 {
			count++
		}
	}
	var lastCommit time.Time
	if len(commits) > 0 {
		if raw := strings.TrimSpace(commits[len(commits)-1].Commit.Committer.Date); raw != "" {
			if t, err := time.Parse(time.RFC3339, raw); err == nil {
				lastCommit = t
			}
		}
	}
	return count, lastCommit, nil
}

func (p *GitHubPoller) failedCheckRuns(ctx context.Context, repo, sha, token string) ([]PRFinding, bool, error) {
	u := fmt.Sprintf("%s/repos/%s/commits/%s/check-runs?%s", p.apiURL(), repo, url.PathEscape(sha), url.Values{
		"filter":   {"latest"},
		"per_page": {"100"},
	}.Encode())

	var resp struct {
		CheckRuns []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
			DetailsURL string `json:"details_url"`
			Output     struct {
				Title   string `json:"title"`
				Summary string `json:"summary"`
				Text    string `json:"text"`
			} `json:"output"`
		} `json:"check_runs"`
	}
	if err := p.getJSON(ctx, u, token, &resp); err != nil {
		return nil, false, fmt.Errorf("list check runs %s@%s: %w", repo, sha, err)
	}

	for _, cr := range resp.CheckRuns {
		if !strings.EqualFold(cr.Status, "completed") {
			return nil, true, nil
		}
	}

	var findings []PRFinding
	for _, cr := range resp.CheckRuns {
		conclusion := strings.ToLower(cr.Conclusion)
		switch conclusion {
		case "failure", "timed_out", "cancelled", "action_required":
		default:
			continue
		}
		if len(findings) >= MaxPRFindings {
			break
		}

		summaryText := strings.TrimSpace(cr.Output.Title)
		if s := strings.TrimSpace(cr.Output.Summary); s != "" {
			if summaryText != "" {
				summaryText += "\n\n" + s
			} else {
				summaryText = s
			}
		}

		detailsURL := sanitizeCheckURL(cr.HTMLURL)
		if detailsURL == "" {
			detailsURL = sanitizeCheckURL(cr.DetailsURL)
		}

		findings = append(findings, PRFinding{
			Kind:       PRFindingCIFailure,
			Name:       wrapUntrusted(cr.Name, MaxCheckNameBytes),
			Conclusion: conclusion,
			Summary:    wrapUntrusted(summaryText, MaxCheckSummaryBytes),
			Output:     wrapUntrusted(cr.Output.Text, MaxCheckOutputBytes),
			DetailsURL: detailsURL,
		})
	}
	return findings, false, nil
}

const reviewThreadsQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 50) {
        nodes {
          isResolved
          path
          line
          comments(last: 20) {
            nodes {
              author {
                __typename
                login
              }
              authorAssociation
              body
              url
            }
          }
        }
      }
    }
  }
}`

type reviewAuthor struct {
	TypeName string `json:"__typename"`
	Login    string `json:"login"`
}

type reviewComment struct {
	Author            *reviewAuthor `json:"author"`
	AuthorAssociation string        `json:"authorAssociation"`
	Body              string        `json:"body"`
	URL               string        `json:"url"`
}

func (p *GitHubPoller) unresolvedReviewThreads(ctx context.Context, repo string, number int, reviewers []string, limit int, token string) ([]PRFinding, error) {
	if limit <= 0 {
		return nil, nil
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("invalid repo %q", repo)
	}

	var resp struct {
		Repository *struct {
			PullRequest *struct {
				ReviewThreads struct {
					Nodes []struct {
						IsResolved bool   `json:"isResolved"`
						Path       string `json:"path"`
						Line       *int   `json:"line"`
						Comments   struct {
							Nodes []reviewComment `json:"nodes"`
						} `json:"comments"`
					} `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	err := p.postGraphQL(ctx, token, reviewThreadsQuery, map[string]any{
		"owner":  owner,
		"name":   name,
		"number": number,
	}, &resp)
	if err != nil {
		return nil, fmt.Errorf("list review threads %s#%d: %w", repo, number, err)
	}
	if resp.Repository == nil || resp.Repository.PullRequest == nil {
		return nil, nil
	}

	reviewerSet := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		reviewerSet[strings.ToLower(r)] = true
	}

	var findings []PRFinding
	for _, th := range resp.Repository.PullRequest.ReviewThreads.Nodes {
		if len(findings) >= limit {
			break
		}
		if th.IsResolved || len(th.Comments.Nodes) == 0 {
			continue
		}
		last := th.Comments.Nodes[len(th.Comments.Nodes)-1]
		if !isTrustedReviewer(last.Author, last.AuthorAssociation, reviewerSet) {
			continue
		}

		loc := strings.TrimSpace(th.Path)
		if loc != "" && th.Line != nil && *th.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, *th.Line)
		}
		if loc == "" {
			loc = "review-thread"
		}

		lastText := formatReviewComment(last)
		summary := wrapUntrusted(lastText, MaxCheckSummaryBytes)
		var output string
		if len(th.Comments.Nodes) > 1 || len(lastText) > MaxCheckSummaryBytes {
			parts := make([]string, 0, len(th.Comments.Nodes))
			for _, c := range th.Comments.Nodes {
				if s := formatReviewComment(c); s != "" {
					parts = append(parts, s)
				}
			}
			output = wrapUntrusted(strings.Join(parts, "\n\n"), MaxCheckOutputBytes)
		}

		findings = append(findings, PRFinding{
			Kind:       PRFindingReviewThread,
			Name:       wrapUntrusted(loc, MaxCheckNameBytes),
			Summary:    summary,
			Output:     output,
			DetailsURL: sanitizeCheckURL(last.URL),
		})
	}
	return findings, nil
}

func isTrustedReviewer(author *reviewAuthor, association string, reviewers map[string]bool) bool {
	if author == nil || author.Login == "" {
		return false
	}
	if strings.EqualFold(author.TypeName, "Bot") {
		return false
	}
	if len(reviewers) > 0 {
		return reviewers[strings.ToLower(author.Login)]
	}
	switch strings.ToUpper(association) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

type issueComment struct {
	User *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	AuthorAssociation string `json:"author_association"`
	CreatedAt         string `json:"created_at"`
	Body              string `json:"body"`
	HTMLURL           string `json:"html_url"`
}

// prMentionRe matches an @mention of a GitHub user or team while avoiding
// emails or package versions like foo@example.com or pkg@v1.
var prMentionRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])@[A-Za-z0-9]`)

func hasMention(body string) bool {
	return prMentionRe.MatchString(body)
}

func (p *GitHubPoller) recentPRComments(ctx context.Context, repo string, number int, since time.Time, reviewers []string, limit int, token string) ([]PRFinding, error) {
	if limit <= 0 || since.IsZero() {
		return nil, nil
	}
	u := fmt.Sprintf("%s/repos/%s/issues/%d/comments?%s", p.apiURL(), repo, number, url.Values{
		"since":    {since.UTC().Format(time.RFC3339)},
		"per_page": {"100"},
	}.Encode())

	var comments []issueComment
	if err := p.getJSON(ctx, u, token, &comments); err != nil {
		return nil, fmt.Errorf("list PR comments %s#%d: %w", repo, number, err)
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
		createdAt, err := time.Parse(time.RFC3339, strings.TrimSpace(c.CreatedAt))
		if err != nil || !createdAt.After(since) {
			continue
		}
		var author *reviewAuthor
		if c.User != nil {
			author = &reviewAuthor{
				TypeName: c.User.Type,
				Login:    c.User.Login,
			}
		}
		if !isTrustedReviewer(author, c.AuthorAssociation, reviewerSet) {
			continue
		}
		if hasMention(c.Body) {
			continue
		}
		body := question.Sanitize(c.Body)
		if body == "" {
			continue
		}
		text := author.Login + ": " + body
		summary := wrapUntrusted(text, MaxCheckSummaryBytes)
		var output string
		if len(text) > MaxCheckSummaryBytes {
			output = wrapUntrusted(text, MaxCheckOutputBytes)
		}
		findings = append(findings, PRFinding{
			Kind:       PRFindingComment,
			Name:       wrapUntrusted(author.Login, MaxCheckNameBytes),
			Summary:    summary,
			Output:     output,
			DetailsURL: sanitizeCheckURL(c.HTMLURL),
		})
	}
	return findings, nil
}

func formatReviewComment(c reviewComment) string {
	author := "unknown"
	if c.Author != nil && c.Author.Login != "" {
		author = c.Author.Login
	}
	body := question.Sanitize(c.Body)
	if body == "" {
		return author + ":"
	}
	return author + ": " + body
}

var untrustedTagRe = regexp.MustCompile(`(?i)<(/?)untrusted-content>`)

// wrapUntrusted strips control characters, escapes embedded untrusted-content
// tags, bounds text to maxBytes on a UTF-8 rune boundary, and wraps non-empty
// text in <untrusted-content>...</untrusted-content>.
func wrapUntrusted(text string, maxBytes int) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, text)
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	text = untrustedTagRe.ReplaceAllString(text, "&lt;${1}untrusted-content&gt;")
	if maxBytes > 0 && len(text) > maxBytes {
		const suffix = "… [truncated]"
		limit := maxBytes - len(suffix)
		if limit < 0 {
			limit = 0
		}
		text = truncateUTF8(text, limit) + suffix
	}
	return "<untrusted-content>" + text + "</untrusted-content>"
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimRightFunc(s[:n], unicode.IsSpace)
}

func sanitizeCheckURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return ""
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return ""
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
	}
	return raw
}

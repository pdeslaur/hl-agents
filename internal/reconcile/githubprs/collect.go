package githubprs

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// Finding kinds.
const (
	FindingCIFailure     = "ci_failure"
	FindingMergeConflict = "merge_conflict"
	FindingReviewThread  = "review_thread"
	FindingComment       = "comment"
)

// Bounds on untrusted CI check text before it reaches an agent prompt.
const (
	MaxCheckNameBytes    = 256
	MaxCheckSummaryBytes = 2048
	MaxCheckOutputBytes  = 8192
	MaxFindings          = 20
)

// collect returns what's wrong with c, up to MaxFindings. When pending is true, CI checks are still running and
// the pull request has to wait for the next poll, whatever else is wrong with it.
func (s *Source) collect(ctx context.Context, repo, token string, c *candidate) (findings []reconcile.PRFinding, pending bool, err error) {
	if s.Filter.IncludeConflicts && c.conflicted {
		findings = append(findings, reconcile.PRFinding{
			Kind:    FindingMergeConflict,
			Name:    "merge-conflict",
			Summary: fmt.Sprintf("Branch %s has merge conflicts with %s.", c.pr.HeadRef, c.pr.BaseRef),
		})
	}

	if s.Filter.IncludeCI {
		ciFindings, pending, err := s.failedCheckRuns(ctx, repo, c.pr.HeadSHA, token)
		if err != nil || pending {
			return nil, pending, err
		}
		findings = append(findings, ciFindings...)
	}

	if s.Filter.IncludeReviews && len(findings) < MaxFindings {
		reviewFindings, err := s.unresolvedReviewThreads(ctx, repo, c.pr.Number, s.Filter.Reviewers, MaxFindings-len(findings), token)
		if err != nil {
			return nil, false, err
		}
		findings = append(findings, reviewFindings...)
	}

	if s.Filter.IncludeComments && len(findings) < MaxFindings {
		commentFindings, err := s.recentComments(ctx, repo, c.pr.Number, c.lastCommit, s.Filter.Reviewers, MaxFindings-len(findings), token)
		if err != nil {
			return nil, false, err
		}
		findings = append(findings, commentFindings...)
	}

	if !s.Filter.IncludeCI && len(findings) > 0 {
		_, pending, err := s.failedCheckRuns(ctx, repo, c.pr.HeadSHA, token)
		if err != nil || pending {
			return nil, pending, err
		}
	}
	return findings, false, nil
}

func (s *Source) failedCheckRuns(ctx context.Context, repo, sha, token string) ([]reconcile.PRFinding, bool, error) {
	runs, err := s.Client.ListCheckRuns(ctx, token, repo, sha)
	if err != nil {
		return nil, false, err
	}

	for _, cr := range runs {
		if !strings.EqualFold(cr.Status, "completed") {
			return nil, true, nil
		}
	}

	var findings []reconcile.PRFinding
	for _, cr := range runs {
		conclusion := strings.ToLower(cr.Conclusion)
		switch conclusion {
		case "failure", "timed_out", "cancelled", "action_required":
		default:
			continue
		}
		if len(findings) >= MaxFindings {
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

		findings = append(findings, reconcile.PRFinding{
			Kind:       FindingCIFailure,
			Name:       untrusted.Wrap(cr.Name, MaxCheckNameBytes),
			Conclusion: conclusion,
			Summary:    untrusted.Wrap(summaryText, MaxCheckSummaryBytes),
			Output:     untrusted.Wrap(cr.Text, MaxCheckOutputBytes),
			DetailsURL: detailsURL,
		})
	}
	return findings, false, nil
}

func (s *Source) unresolvedReviewThreads(ctx context.Context, repo string, number int, reviewers []string, limit int, token string) ([]reconcile.PRFinding, error) {
	if limit <= 0 {
		return nil, nil
	}
	threads, err := s.Client.ListReviewThreads(ctx, token, repo, number)
	if err != nil {
		return nil, err
	}

	reviewerSet := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		reviewerSet[strings.ToLower(r)] = true
	}

	var findings []reconcile.PRFinding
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

		findings = append(findings, reconcile.PRFinding{
			Kind:       FindingReviewThread,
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

// mentionRe matches an @mention of a user or team, but not foo@example.com or pkg@v1.
var mentionRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])@[A-Za-z0-9]`)

func hasMention(body string) bool {
	return mentionRe.MatchString(body)
}

func (s *Source) recentComments(ctx context.Context, repo string, number int, since time.Time, reviewers []string, limit int, token string) ([]reconcile.PRFinding, error) {
	if limit <= 0 || since.IsZero() {
		return nil, nil
	}
	comments, err := s.Client.ListComments(ctx, token, repo, number, since)
	if err != nil {
		return nil, err
	}

	reviewerSet := make(map[string]bool, len(reviewers))
	for _, r := range reviewers {
		reviewerSet[strings.ToLower(r)] = true
	}

	var findings []reconcile.PRFinding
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
		findings = append(findings, reconcile.PRFinding{
			Kind:       FindingComment,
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

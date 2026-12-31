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
	FindingMergeConflict = "merge_conflict"
	FindingReviewThread  = "review_thread"
	FindingComment       = "comment"
)

var failedConclusions = []string{"failure", "timed_out", "cancelled", "action_required"}

// collect returns what's wrong with c, up to reconcile.MaxFindings. When pending is true, CI checks are still running
// and the pull request has to wait for the next poll, whatever else is wrong with it.
func (s *Source) collect(ctx context.Context, repo, token string, c *candidate) (findings []reconcile.PRFinding, pending bool, err error) {
	if s.Filter.IncludeConflicts && c.conflicted {
		findings = append(findings, reconcile.PRFinding{
			Kind:    FindingMergeConflict,
			Name:    "merge-conflict",
			Summary: fmt.Sprintf("Branch %s has merge conflicts with %s.", c.pr.HeadRef, c.pr.BaseRef),
		})
	}

	if s.Filter.IncludeCI {
		ciFindings, pending, err := reconcile.FailedChecks(ctx, s.Client, token, repo, c.pr.HeadSHA, failedConclusions)
		if err != nil || pending {
			return nil, pending, err
		}
		findings = append(findings, ciFindings...)
	}

	if s.Filter.IncludeReviews && len(findings) < reconcile.MaxFindings {
		reviewFindings, err := s.unresolvedReviewThreads(ctx, repo, c.pr.Number, s.Filter.Reviewers, reconcile.MaxFindings-len(findings), token)
		if err != nil {
			return nil, false, err
		}
		findings = append(findings, reviewFindings...)
	}

	if s.Filter.IncludeComments && len(findings) < reconcile.MaxFindings {
		commentFindings, err := s.recentComments(ctx, repo, c.pr.Number, c.lastCommit, s.Filter.Reviewers, reconcile.MaxFindings-len(findings), token)
		if err != nil {
			return nil, false, err
		}
		findings = append(findings, commentFindings...)
	}

	if !s.Filter.IncludeCI && len(findings) > 0 {
		_, pending, err := reconcile.FailedChecks(ctx, s.Client, token, repo, c.pr.HeadSHA, failedConclusions)
		if err != nil || pending {
			return nil, pending, err
		}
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
		summary := untrusted.Wrap(lastText, reconcile.MaxFindingSummaryBytes)
		var output string
		if len(th.Comments) > 1 || len(lastText) > reconcile.MaxFindingSummaryBytes {
			parts := make([]string, 0, len(th.Comments))
			for _, c := range th.Comments {
				if s := formatReviewComment(c); s != "" {
					parts = append(parts, s)
				}
			}
			output = untrusted.Wrap(strings.Join(parts, "\n\n"), reconcile.MaxFindingOutputBytes)
		}

		findings = append(findings, reconcile.PRFinding{
			Kind:       FindingReviewThread,
			Name:       untrusted.Wrap(loc, reconcile.MaxFindingNameBytes),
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
		summary := untrusted.Wrap(text, reconcile.MaxFindingSummaryBytes)
		var output string
		if len(text) > reconcile.MaxFindingSummaryBytes {
			output = untrusted.Wrap(text, reconcile.MaxFindingOutputBytes)
		}
		findings = append(findings, reconcile.PRFinding{
			Kind:       FindingComment,
			Name:       untrusted.Wrap(c.Author, reconcile.MaxFindingNameBytes),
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

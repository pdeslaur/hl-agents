package githubprs

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// candidate is a chosen pull request, with what choosing it showed about its problems.
type candidate struct {
	pr         *reconcile.PullRequest
	conflicted bool
	lastCommit time.Time
}

// choose returns the listed pull request as a candidate, or nil to pass over it. Its errors are those of inspect.
func (s *Source) choose(ctx context.Context, repo, token string, listed github.PullRequest, skip reconcile.SkipFunc) (*candidate, error) {
	if !s.Filter.Selects(repo, listed) {
		return nil, nil
	}
	if skip != nil && skip(repo, reconcile.PRRunLabel(listed.Number)) {
		return nil, nil
	}

	detail, err := s.Client.GetPullRequest(ctx, token, repo, listed.Number)
	if err != nil {
		return nil, err
	}
	return s.inspect(ctx, repo, token, listed, detail)
}

// inspect returns the pull request as a candidate, or nil to pass over it. detail is the full response for listed,
// which has already passed the filters. It returns reconcile.ErrNotReady while GitHub checks for conflicts.
func (s *Source) inspect(ctx context.Context, repo, token string, listed, detail github.PullRequest) (*candidate, error) {
	// Defense-in-depth fork check on the full PR response.
	if !reconcile.IsSameRepoPR(repo, detail.Head, detail.Base) {
		return nil, nil
	}
	if !reconcile.MergeabilityKnown(detail) {
		return nil, reconcile.ErrNotReady
	}

	nonMergeCommits, lastCommit, err := s.inspectCommits(ctx, repo, listed.Number, token)
	if err != nil {
		return nil, err
	}
	if nonMergeCommits >= s.Filter.MaxCommits {
		return nil, nil
	}

	return &candidate{
		pr: &reconcile.PullRequest{
			Number:  listed.Number,
			Title:   listed.Title,
			Body:    listed.Body,
			HTMLURL: listed.HTMLURL,
			Author:  listed.Author,
			Labels:  listed.Labels,
			HeadRef: cmp.Or(detail.Head.Ref, listed.Head.Ref),
			HeadSHA: cmp.Or(detail.Head.SHA, listed.Head.SHA),
			BaseRef: cmp.Or(detail.Base.Ref, listed.Base.Ref),
			Draft:   listed.Draft,
		},
		conflicted: !*detail.Mergeable || strings.EqualFold(detail.MergeableState, "dirty"),
		lastCommit: lastCommit,
	}, nil
}

func (s *Source) inspectCommits(ctx context.Context, repo string, number int, token string) (int, time.Time, error) {
	commits, err := s.Client.ListPullRequestCommits(ctx, token, repo, number)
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

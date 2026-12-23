package githubreviews

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// DefaultCheckApp is the slug of the GitHub App behind the tokens of octo-sts.dev.
const DefaultCheckApp = "octo-sts"

const actionsApp = "github-actions"

// ciStartDelay is how long after a push CI gets to show up in the commit's checks.
const ciStartDelay = 2 * time.Minute

const shortSHALen = 12

// Source implements reconcile.Source with the open non-fork pull requests whose latest commit passed CI and has
// no completed review.
type Source struct {
	Selector reconcile.PRSelector
	// CheckName is the name of the check that reviews are published as. It's required.
	CheckName string
	// CheckApp is the slug of the GitHub App that publishes the check, DefaultCheckApp when it's empty. A check
	// with the same name from another app isn't a review.
	CheckApp string
	Client   *github.Client

	// hooks makes the Hooks of a review, nil when it has none.
	hooks func(repo string, pr *reconcile.PullRequest) reconcile.Hooks
	// unpublished reports whether a commit has a result that isn't on GitHub yet. It's nil without a store of them.
	unpublished func(repo, commit string) bool
	// publish tries again to publish those results. It's nil when unpublished is.
	publish func(ctx context.Context)
}

// Next returns the oldest pull request to review in the first of repos that has one, or nil when there's none.
// The item's PR.HeadSHA is the commit to publish the review on, even if the branch has moved since.
func (s *Source) Next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if s.CheckName == "" {
		return nil, errors.New("githubReviews trigger: check name is required")
	}
	if s.publish != nil {
		s.publish(ctx)
	}
	log := clog.FromContext(ctx)
	var errs []error
	polled := false
	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubReviews trigger: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		item, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubReviews trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if item != nil {
			return item, nil
		}
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubReviews trigger: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	prs, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open", OldestFirst: true})
	if err != nil {
		return nil, err
	}
	for _, listed := range prs {
		if !s.Selector.Selects(repo, listed) {
			continue
		}
		// The branch can have moved since the list, so everything below uses this response.
		pr, err := s.Client.GetPullRequest(ctx, token, repo, listed.Number)
		if err != nil {
			return nil, err
		}
		if !s.Selector.Selects(repo, pr) || !mergeable(pr) {
			continue
		}
		if s.unpublished != nil && s.unpublished(repo, pr.Head.SHA) {
			continue
		}
		label := runLabel(pr.Number, pr.Head.SHA)
		if skip != nil && skip(repo, label) {
			continue
		}
		ready, err := s.needsReview(ctx, token, repo, pr)
		if err != nil {
			return nil, err
		}
		if !ready {
			continue
		}
		item := &reconcile.WorkItem{
			Repo:             repo,
			Label:            label,
			Branch:           pr.Head.Ref,
			CheckoutExisting: true,
			PR: &reconcile.PullRequest{
				Number:  pr.Number,
				Title:   pr.Title,
				Body:    pr.Body,
				HTMLURL: pr.HTMLURL,
				Author:  pr.Author,
				Labels:  pr.Labels,
				HeadRef: pr.Head.Ref,
				HeadSHA: pr.Head.SHA,
				BaseRef: pr.Base.Ref,
				Draft:   pr.Draft,
			},
		}
		if s.hooks != nil {
			item.Hooks = s.hooks(repo, item.PR)
		}
		return item, nil
	}
	return nil, nil
}

// runLabel has the commit, so that dailyAttempts counts per commit and not per pull request.
func runLabel(number int, sha string) string {
	return fmt.Sprintf("%s-%s", reconcile.PRRunLabel(number), sha[:min(len(sha), shortSHALen)])
}

// mergeable is false for a conflict, and while GitHub still checks for one.
func mergeable(pr github.PullRequest) bool {
	return pr.Mergeable != nil && *pr.Mergeable &&
		!strings.EqualFold(pr.MergeableState, "unknown") && !strings.EqualFold(pr.MergeableState, "dirty")
}

// needsReview reports whether CI passed on pr's latest commit and no review of it is completed.
func (s *Source) needsReview(ctx context.Context, token, repo string, pr github.PullRequest) (bool, error) {
	checkApp := cmp.Or(s.CheckApp, DefaultCheckApp)

	// Read before the check runs, so that a job that starts in between is seen.
	suites, err := s.Client.ListCheckSuites(ctx, token, repo, pr.Head.SHA)
	if err != nil {
		return false, err
	}
	var firstSuite time.Time
	for _, suite := range suites {
		if firstSuite.IsZero() || suite.CreatedAt.Before(firstSuite) {
			firstSuite = suite.CreatedAt
		}
		// This one can hold the review's own check. Its other checks are judged one by one below.
		if suite.App == checkApp {
			continue
		}
		if suite.App != actionsApp && suite.CheckRuns == 0 {
			continue
		}
		if !passed(suite.Status, suite.Conclusion) {
			return false, nil
		}
	}
	// Suites can be older than the pull request, whose opening starts CI too.
	if time.Since(firstSuite) < ciStartDelay || time.Since(pr.UpdatedAt) < ciStartDelay {
		return false, nil
	}

	runs, err := s.Client.ListCheckRuns(ctx, token, repo, pr.Head.SHA)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if run.App == checkApp && run.Name == s.CheckName {
			// The dispatcher doesn't poll while the agent runs, so an unfinished review was abandoned.
			if run.Status == StatusCompleted {
				return false, nil
			}
			continue
		}
		if !passed(run.Status, run.Conclusion) {
			return false, nil
		}
	}
	return true, nil
}

func passed(status, conclusion string) bool {
	if status != StatusCompleted {
		return false
	}
	switch conclusion {
	case ConclusionSuccess, ConclusionNeutral, "skipped":
		return true
	default:
		return false
	}
}

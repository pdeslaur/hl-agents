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
// no completed review. While it looks for one, it publishes a skipped check on those that ExcludeLabels or Paths leave
// out.
type Source struct {
	Selector reconcile.PRSelector
	// Paths, when it has any, restricts reviews to pull requests that change a file in one of them. They're patterns as
	// in reconcile.MatchesPath.
	Paths []string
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
	// publishSkipped creates a skipped check on commit. Without it, pull requests are passed over silently.
	publishSkipped func(ctx context.Context, repo, commit string, output github.CheckOutput) error
}

// Next returns the oldest pull request to review in the first of repos that has one, or nil when there's none.
// The item's PR.HeadSHA is the commit to publish the review on, even if the branch has moved since.
func (s *Source) Next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if s.CheckName == "" {
		return nil, errors.New("githubReviews reconciler: check name is required")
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
				log.Warn("githubReviews reconciler: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		item, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubReviews reconciler: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if item != nil {
			return item, nil
		}
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubReviews reconciler: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	prs, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open", OldestFirst: true})
	if err != nil {
		return nil, err
	}
	selector := s.inspected()
	for _, listed := range prs {
		if !selector.Selects(repo, listed) {
			continue
		}
		// The branch can have moved since the list, so everything below uses this response.
		pr, err := s.Client.GetPullRequest(ctx, token, repo, listed.Number)
		if err != nil {
			return nil, err
		}
		item, err := s.workItem(ctx, repo, token, pr, skip)
		if errors.Is(err, reconcile.ErrNotReady) {
			continue
		}
		if item != nil || err != nil {
			return item, err
		}
	}
	return nil, nil
}

// inspected selects the pull requests to look at: excluded ones that pass the other filters get a check too.
func (s *Source) inspected() reconcile.PRSelector {
	selector := s.Selector
	selector.ExcludeLabels = nil
	return selector
}

// workItem returns the review of pr, or nil when it needs none now. It returns reconcile.ErrNotReady while GitHub checks
// for conflicts or CI gets time to start. It publishes a skipped check when pr needs one. pr has to be the full response,
// not one from a list.
func (s *Source) workItem(ctx context.Context, repo, token string, pr github.PullRequest, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if !s.inspected().Selects(repo, pr) || s.unpublished != nil && s.unpublished(repo, pr.Head.SHA) {
		return nil, nil
	}
	skipped, err := s.skippedOutput(ctx, token, repo, pr)
	if err != nil {
		return nil, err
	}
	if skipped != nil {
		if err := s.showSkipped(ctx, token, repo, pr.Head.SHA, *skipped); err != nil {
			clog.FromContext(ctx).Warn("publish skipped review check failed", "repo", repo, "pr", pr.Number, "commit", pr.Head.SHA, "err", err)
		}
		return nil, nil
	}
	if !reconcile.MergeabilityKnown(pr) {
		return nil, reconcile.ErrNotReady
	}
	if conflicted := !*pr.Mergeable || strings.EqualFold(pr.MergeableState, "dirty"); conflicted {
		return nil, nil
	}
	label := runLabel(pr.Number, pr.Head.SHA)
	if skip != nil && skip(repo, label) {
		return nil, nil
	}
	ready, err := s.needsReview(ctx, token, repo, pr)
	if !ready || err != nil {
		return nil, err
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

// FollowUp implements reconcile.FollowUp. It publishes the results of earlier reviews that aren't on GitHub yet.
func (s *Source) FollowUp(ctx context.Context) []string {
	if s.publish != nil {
		s.publish(ctx)
	}
	return nil
}

// Resolver returns the Resolver for the pull requests in repos. A commit whose checks are still running needs no work
// yet: look it up again after they end. It publishes skipped checks, as Next does.
func (s *Source) Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver {
	return reconcile.NewResolver(repos, tokenFor, s.resolve)
}

func (s *Source) resolve(ctx context.Context, repo, token, label string) (*reconcile.WorkItem, error) {
	number, _ := parseRunLabel(label)
	if number == 0 {
		return nil, fmt.Errorf("%q is not the label of a review: %w", label, reconcile.ErrNotAKey)
	}
	pr, err := s.Client.GetPullRequest(ctx, token, repo, number)
	if errors.Is(err, github.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A newer commit has a key of its own.
	if !pr.ClosedAt.IsZero() || runLabel(number, pr.Head.SHA) != label {
		return nil, nil
	}
	return s.workItem(ctx, repo, token, pr, nil)
}

// Kinds implements reconcile.Matcher.
func (s *Source) Kinds() reconcile.ItemKinds { return reconcile.ItemKinds{PullRequests: true} }

// Match implements reconcile.Matcher. Lists don't show the changed files, or whether CI passed or a review is done. It
// includes pull requests with an excluded label, because their lookup publishes the skipped check.
func (s *Source) Match(repo string, items reconcile.Items) ([]string, error) {
	selector := s.inspected()
	var keys []string
	for _, pr := range items.PullRequests {
		if !selector.Selects(repo, pr) || s.unpublished != nil && s.unpublished(repo, pr.Head.SHA) {
			continue
		}
		keys = append(keys, reconcile.ItemKey(repo, runLabel(pr.Number, pr.Head.SHA)))
	}
	return keys, nil
}

// skippedOutput returns why pr isn't reviewed whatever its CI does, or nil when it can be.
func (s *Source) skippedOutput(ctx context.Context, token, repo string, pr github.PullRequest) (*github.CheckOutput, error) {
	if label := s.Selector.ExcludedBy(pr); label != "" {
		return &github.CheckOutput{
			Title:   fmt.Sprintf("Skipped because of the label %q", label),
			Summary: fmt.Sprintf("Pull requests with the label %q aren't reviewed. Remove it to get a review.", label),
		}, nil
	}
	if len(s.Paths) == 0 {
		return nil, nil
	}
	files, err := s.Client.ListPullRequestFiles(ctx, token, repo, pr.Number)
	if err != nil {
		return nil, err
	}
	// GitHub leaves out the files over its limit, and one of those can match.
	if len(files) >= github.MaxPullRequestFiles {
		return nil, nil
	}
	for _, f := range files {
		for _, p := range []string{f.Path, f.PreviousPath} {
			if p == "" {
				continue
			}
			if ok, err := reconcile.MatchesPath(s.Paths, p); ok || err != nil {
				return nil, err
			}
		}
	}
	return &github.CheckOutput{
		Title:   "Skipped because no reviewed path changed",
		Summary: fmt.Sprintf("Only pull requests that change one of these paths are reviewed: %s", strings.Join(s.Paths, ", ")),
	}, nil
}

// showSkipped publishes a skipped check, unless the commit already has a check of the review.
func (s *Source) showSkipped(ctx context.Context, token, repo, commit string, output github.CheckOutput) error {
	if s.publishSkipped == nil {
		return nil
	}
	runs, err := s.Client.ListCheckRuns(ctx, token, repo, commit)
	if err != nil {
		return err
	}
	for _, run := range runs {
		// A checksIdentity of the wrong app would otherwise add a skipped check at every poll.
		if run.Name == s.CheckName && (run.App == cmp.Or(s.CheckApp, DefaultCheckApp) || run.Conclusion == ConclusionSkipped) {
			return nil
		}
	}
	return s.publishSkipped(ctx, repo, commit, output)
}

// runLabel has the commit, so that dailyAttempts counts per commit and not per pull request.
func runLabel(number int, sha string) string {
	return fmt.Sprintf("%s-%s", reconcile.PRRunLabel(number), sha[:min(len(sha), shortSHALen)])
}

// parseRunLabel returns the pull request and the commit in a label from runLabel, or zero values for another label.
func parseRunLabel(label string) (number int, commit string) {
	parts := strings.SplitN(label, "-", 3)
	if len(parts) != 3 {
		return 0, ""
	}
	if number = reconcile.PRNumber(parts[0] + "-" + parts[1]); number == 0 {
		return 0, ""
	}
	return number, parts[2]
}

// Overlap reports whether the labels a and b are of reviews in one repository that can't go on at once: those of one
// pull request, or of one commit, which share a check.
func Overlap(a, b string) bool {
	numberA, commitA := parseRunLabel(a)
	numberB, commitB := parseRunLabel(b)
	return numberA != 0 && numberB != 0 && (numberA == numberB || commitA == commitB)
}

// needsReview reports whether CI passed on pr's latest commit and no review of it is completed. A skipped
// check isn't a review. It returns reconcile.ErrNotReady while CI gets time to start.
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
		return false, reconcile.ErrNotReady
	}

	runs, err := s.Client.ListCheckRuns(ctx, token, repo, pr.Head.SHA)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if run.App == checkApp && run.Name == s.CheckName {
			// The dispatcher looks no commit up while a run reviews it, so an unfinished review was abandoned.
			if run.Status == StatusCompleted && run.Conclusion != ConclusionSkipped {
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
	case ConclusionSuccess, ConclusionNeutral, ConclusionSkipped:
		return true
	default:
		return false
	}
}

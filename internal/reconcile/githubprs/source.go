// Package githubprs finds the open GitHub pull requests that have a problem for an agent to fix.
package githubprs

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// DefaultMaxCommits is the default for Filter.MaxCommits.
const DefaultMaxCommits = 5

// Filter selects which open GitHub pull requests are actionable.
type Filter struct {
	reconcile.PRSelector
	// MaxCommits skips PRs with at least this many non-merge commits.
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

// Work is the reconciler data exposed as .Data for a githubPRs work item.
type Work struct {
	PR       *reconcile.PullRequest `json:"pr"`
	Findings []reconcile.PRFinding  `json:"findings"`
}

// Source implements reconcile.Source with the open non-fork pull requests that have actionable findings.
type Source struct {
	Filter Filter
	Client *github.Client
}

// New returns the Source that t configures.
func New(t *fleet.GitHubPRsReconciler, client *github.Client) *Source {
	return &Source{
		Filter: Filter{
			PRSelector: reconcile.PRSelector{
				BranchPrefix:  t.BranchPrefix,
				Label:         t.Label,
				ExcludeLabels: t.ExcludeLabels,
				Authors:       t.Authors,
				SkipAssigned:  boolDefault(t.SkipAssigned, true),
			},
			MaxCommits:       cmp.Or(t.MaxCommits, DefaultMaxCommits),
			IncludeCI:        boolDefault(t.IncludeCI, true),
			IncludeConflicts: boolDefault(t.IncludeConflicts, true),
			IncludeReviews:   boolDefault(t.IncludeReviews, true),
			IncludeComments:  boolDefault(t.IncludeComments, false),
			Reviewers:        t.Reviewers,
		},
		Client: client,
	}
}

func boolDefault(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

// Next returns the first actionable pull request across repos, or nil when there's none.
func (s *Source) Next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	log := clog.FromContext(ctx)
	var errs []error
	polled := false
	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubPRs reconciler: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		item, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubPRs reconciler: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if item != nil {
			return item, nil
		}
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubPRs reconciler: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

// nextInRepo returns the oldest open pull request in repo that choose accepts and that has findings, or nil.
func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if repo == "" {
		return nil, fmt.Errorf("repo is required")
	}
	listed, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open", OldestFirst: true})
	if err != nil {
		return nil, err
	}
	for _, item := range listed {
		c, err := s.choose(ctx, repo, token, item, skip)
		if errors.Is(err, reconcile.ErrNotReady) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if item, err := s.workItem(ctx, repo, token, c); item != nil || err != nil {
			return item, err
		}
	}
	return nil, nil
}

// workItem returns the work on c, or nil when nothing is wrong with it or its checks are still running.
func (s *Source) workItem(ctx context.Context, repo, token string, c *candidate) (*reconcile.WorkItem, error) {
	findings, pending, err := s.collect(ctx, repo, token, c)
	if err != nil || pending || len(findings) == 0 {
		return nil, err
	}
	return &reconcile.WorkItem{
		Repo:             repo,
		Label:            reconcile.PRRunLabel(c.pr.Number),
		Branch:           c.pr.HeadRef,
		CheckoutExisting: true,
		PR:               c.pr,
		Findings:         findings,
		Data: &Work{
			PR:       c.pr,
			Findings: findings,
		},
	}, nil
}

// Kinds implements reconcile.Matcher.
func (s *Source) Kinds() reconcile.ItemKinds { return reconcile.ItemKinds{PullRequests: true} }

// Match implements reconcile.Matcher. Lists don't show whether a pull request has a problem or too many commits.
func (s *Source) Match(repo string, items reconcile.Items) ([]string, error) {
	var keys []string
	for _, pr := range items.PullRequests {
		if s.Filter.Selects(repo, pr) {
			keys = append(keys, reconcile.ItemKey(repo, reconcile.PRRunLabel(pr.Number)))
		}
	}
	return keys, nil
}

// Resolver returns the Resolver for the pull requests in repos. A pull request whose checks are still running needs no
// work yet: look it up again after they end.
func (s *Source) Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver {
	return reconcile.NewResolver(repos, tokenFor, s.resolve)
}

func (s *Source) resolve(ctx context.Context, repo, token, label string) (*reconcile.WorkItem, error) {
	number := reconcile.PRNumber(label)
	if number == 0 {
		return nil, fmt.Errorf("%q is not the label of a pull request: %w", label, reconcile.ErrNotAKey)
	}
	pr, err := s.Client.GetPullRequest(ctx, token, repo, number)
	if errors.Is(err, github.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !pr.ClosedAt.IsZero() || !s.Filter.Selects(repo, pr) {
		return nil, nil
	}
	c, err := s.inspect(ctx, repo, token, pr, pr)
	if c == nil || err != nil {
		return nil, err
	}
	return s.workItem(ctx, repo, token, c)
}

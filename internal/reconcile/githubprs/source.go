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

// Work is the trigger data exposed as .Data for a githubPRs work item.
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
func New(t *fleet.GitHubPRsTrigger, client *github.Client) *Source {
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
				log.Warn("githubPRs trigger: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		pr, findings, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubPRs trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if pr == nil {
			continue
		}
		return &reconcile.WorkItem{
			Repo:             repo,
			Label:            reconcile.PRRunLabel(pr.Number),
			Branch:           pr.HeadRef,
			CheckoutExisting: true,
			PR:               pr,
			Findings:         findings,
			Data: &Work{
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

// nextInRepo returns the oldest open pull request in repo that choose accepts and that has findings, or nil.
func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.PullRequest, []reconcile.PRFinding, error) {
	if repo == "" {
		return nil, nil, fmt.Errorf("repo is required")
	}
	listed, err := s.Client.ListPullRequests(ctx, token, repo, github.PullRequestQuery{State: "open", OldestFirst: true})
	if err != nil {
		return nil, nil, err
	}
	for _, item := range listed {
		c, err := s.choose(ctx, repo, token, item, skip)
		if err != nil {
			return nil, nil, err
		}
		if c == nil {
			continue
		}
		findings, pending, err := s.collect(ctx, repo, token, c)
		if err != nil {
			return nil, nil, err
		}
		if pending || len(findings) == 0 {
			continue
		}
		return c.pr, findings, nil
	}
	return nil, nil, nil
}

// Package githubbranch finds the default branches of GitHub repositories whose latest commit failed its checks.
package githubbranch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const actionsApp = "github-actions"

const shortSHALen = 12

var failedConclusions = []string{"failure", "timed_out"}

// Work is the reconciler data exposed as .Data for a githubBranch work item.
type Work struct {
	// Branch is the default branch.
	Branch string `json:"branch"`
	// Commit is the one whose checks failed. The run's checkout can be newer.
	Commit string `json:"commit"`
}

// Source implements reconcile.Source with the default branches whose latest commit has a failed check, and no open
// pull request to fix it.
type Source struct {
	branchPrefix string
	client       *github.Client
}

// New returns the Source that t configures, whose BranchPrefix has to be valid.
func New(t *fleet.GitHubBranchReconciler, client *github.Client) *Source {
	return &Source{branchPrefix: cmp.Or(t.BranchPrefix, fleet.DefaultFixBranchPrefix), client: client}
}

// Next returns the first broken default branch across repos, or nil when there's none.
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
				log.Warn("githubBranch reconciler: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		item, err := s.nextInRepo(ctx, repo, tok, skip)
		if err != nil {
			log.Warn("githubBranch reconciler: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if item != nil {
			return item, nil
		}
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubBranch reconciler: all repositories failed: %w", errors.Join(errs...))
	}
	return nil, nil
}

func (s *Source) nextInRepo(ctx context.Context, repo, token string, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	branch, err := reconcile.ReadDefaultBranch(ctx, s.client, token, repo)
	if err != nil {
		return nil, err
	}
	if skip != nil && skip(repo, s.runLabel(branch.Commit)) {
		return nil, nil
	}
	return s.workItem(ctx, repo, token, branch)
}

// Kinds implements reconcile.Matcher.
func (s *Source) Kinds() reconcile.ItemKinds { return reconcile.ItemKinds{DefaultBranch: true} }

// Match implements reconcile.Matcher with the latest commit of the default branch, healthy or not.
func (s *Source) Match(repo string, items reconcile.Items) ([]string, error) {
	if items.DefaultBranch == nil {
		return nil, nil
	}
	return []string{reconcile.ItemKey(repo, s.runLabel(items.DefaultBranch.Commit))}, nil
}

// Resolver returns the Resolver for the default branches of repos. A commit whose checks are still running needs no
// work yet: look it up again after they end.
func (s *Source) Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver {
	return reconcile.NewResolver(repos, tokenFor, s.resolve)
}

func (s *Source) resolve(ctx context.Context, repo, token, label string) (*reconcile.WorkItem, error) {
	if !strings.HasPrefix(label, s.runLabel("")) {
		return nil, fmt.Errorf("%q is not the label of a commit to fix: %w", label, reconcile.ErrNotAKey)
	}
	branch, err := reconcile.ReadDefaultBranch(ctx, s.client, token, repo)
	if err != nil {
		return nil, err
	}
	// A newer commit has a key of its own.
	if s.runLabel(branch.Commit) != label {
		return nil, nil
	}
	return s.workItem(ctx, repo, token, branch)
}

// workItem returns the fix of branch, or nil when it needs none now.
func (s *Source) workItem(ctx context.Context, repo, token string, branch reconcile.Branch) (*reconcile.WorkItem, error) {
	// Read before the check runs, so that a job that starts in between is seen.
	completed, err := s.suitesCompleted(ctx, repo, token, branch.Commit)
	if err != nil || !completed {
		return nil, err
	}
	findings, pending, err := reconcile.FailedChecks(ctx, s.client, token, repo, branch.Commit, failedConclusions)
	if err != nil || pending || len(findings) == 0 {
		return nil, err
	}
	fixing, err := s.hasFix(ctx, repo, token, branch.Name)
	if err != nil || fixing {
		return nil, err
	}
	label := s.runLabel(branch.Commit)
	return &reconcile.WorkItem{
		Repo:     repo,
		Label:    label,
		Branch:   "agent/" + label,
		Findings: findings,
		Data:     &Work{Branch: branch.Name, Commit: branch.Commit},
		Work:     branch.Name + "@" + shortSHA(branch.Commit),
	}, nil
}

func (s *Source) suitesCompleted(ctx context.Context, repo, token, commit string) (bool, error) {
	suites, err := s.client.ListCheckSuites(ctx, token, repo, commit)
	if err != nil {
		return false, err
	}
	for _, suite := range suites {
		// Other apps' suites without check runs can stay queued forever. Those of GitHub Actions are about to start jobs.
		if suite.App != actionsApp && suite.CheckRuns == 0 {
			continue
		}
		if suite.Status != "completed" {
			return false, nil
		}
	}
	return true, nil
}

// hasFix reports whether a pull request into the branch named base is open from a branch with branchPrefix. One from a
// fork doesn't count, or anyone could hold back the fix.
func (s *Source) hasFix(ctx context.Context, repo, token, base string) (bool, error) {
	prs, err := s.client.ListAllOpenPullRequests(ctx, token, repo)
	if err != nil {
		return false, err
	}
	for _, pr := range prs {
		if pr.Base.Ref == base && strings.HasPrefix(pr.Head.Ref, s.branchPrefix) && reconcile.IsSameRepoPR(repo, pr.Head, pr.Base) {
			return true, nil
		}
	}
	return false, nil
}

// runLabel has the commit, so that dailyAttempts counts per commit. The run's branch is agent/<label>, which has to
// start with branchPrefix.
func (s *Source) runLabel(commit string) string {
	return strings.TrimPrefix(s.branchPrefix, "agent/") + "-" + shortSHA(commit)
}

func shortSHA(commit string) string { return commit[:min(len(commit), shortSHALen)] }

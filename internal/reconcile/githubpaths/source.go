// Package githubpaths finds the folders of GitHub repositories that changed since their last audit, and files what
// the audits find as issues.
//
// An audit agent writes its findings to a JSON file in a folder mounted from the host. The microVM is untrusted, so
// ReadFindings checks and sanitizes that file.
package githubpaths

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// ErrTreeTruncated means GitHub cut a recursive tree response short, so its directory SHAs can't be trusted.
var ErrTreeTruncated = errors.New("git tree response truncated")

// Work is the trigger data exposed as .Data for a githubPaths work item.
type Work struct {
	Path    string `json:"path"`
	TreeSHA string `json:"treeSha"`
	// Commit is the commit TreeSHA was read from. The run's checkout can be newer.
	Commit string `json:"commit,omitempty"`
	// PreviousCommit is the Commit of the last completed audit, or empty when none is known.
	PreviousCommit string    `json:"previousCommit,omitempty"`
	Prior          []Finding `json:"prior,omitempty"`
}

// Source implements reconcile.Source with the matching directory audited longest ago, and passes over those
// whose tree SHA hasn't changed since their last completed audit.
type Source struct {
	Paths  []string
	Client *github.Client
	Lookup LookupFunc
	// hooks returns the Hooks of an audit, and adds the open findings to its work.
	hooks func(ctx context.Context, repo string, work *Work) (reconcile.Hooks, error)
}

// Next returns the next path to audit, or nil when all matching paths are unchanged or skipped.
func (s *Source) Next(ctx context.Context, repos []string, tokenFor reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if len(s.Paths) == 0 {
		return nil, errors.New("githubPaths trigger: paths must not be empty")
	}
	log := clog.FromContext(ctx)

	type candidate struct {
		repo      string
		branch    string
		label     string
		work      Work
		auditedAt time.Time
	}

	var candidates []candidate
	var errs []error
	polled := false

	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubPaths trigger: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		branch, err := s.Client.GetDefaultBranch(ctx, tok, repo)
		if err != nil {
			log.Warn("githubPaths trigger: get repo failed", "repo", repo, "err", err)
			errs = append(errs, err)
			continue
		}
		commit, err := s.Client.GetBranchCommit(ctx, tok, repo, branch)
		if err != nil {
			log.Warn("githubPaths trigger: get branch commit failed", "repo", repo, "branch", branch, "err", err)
			errs = append(errs, err)
			continue
		}
		// Asking by the tree's own SHA would change the root folder's saved TreeSHA and audit it again.
		rootSHA, trees, err := s.listTree(ctx, repo, commit, tok)
		if err != nil {
			if errors.Is(err, ErrTreeTruncated) {
				return nil, err
			}
			log.Warn("githubPaths trigger: list tree failed", "repo", repo, "branch", branch, "commit", commit, "err", err)
			errs = append(errs, err)
			continue
		}
		polled = true

		matched, err := ExpandPaths(s.Paths, rootSHA, trees)
		if err != nil {
			return nil, fmt.Errorf("githubPaths trigger: %w", err)
		}
		for _, pw := range matched {
			label := RunLabel(pw.Path)
			if skip != nil && skip(repo, label) {
				continue
			}
			pw.Commit = commit
			var auditedAt time.Time
			if s.Lookup != nil {
				if last, ok := s.Lookup(repo, pw.Path); ok {
					if last.TreeSHA == pw.TreeSHA {
						continue
					}
					auditedAt = last.AuditedAt
					pw.PreviousCommit = last.Commit
				}
			}
			candidates = append(candidates, candidate{
				repo:      repo,
				branch:    branch,
				label:     label,
				work:      pw,
				auditedAt: auditedAt,
			})
		}
	}

	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubPaths trigger: all repositories failed: %w", errors.Join(errs...))
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.auditedAt.Before(best.auditedAt) {
			best = c
		}
	}

	pw := best.work
	item := &reconcile.WorkItem{
		Repo:    best.repo,
		Label:   best.label,
		Branch:  best.branch,
		Data:    &pw,
		Session: "audits",
	}
	if s.hooks != nil {
		var err error
		if item.Hooks, err = s.hooks(ctx, best.repo, &pw); err != nil {
			return nil, err
		}
	}
	return item, nil
}

func (s *Source) listTree(ctx context.Context, repo, commit, token string) (string, []TreeEntry, error) {
	tree, err := s.Client.GetTree(ctx, token, repo, commit)
	if err != nil {
		return "", nil, err
	}
	if tree.Truncated {
		return "", nil, fmt.Errorf("git tree for %s (%s): %w", repo, commit, ErrTreeTruncated)
	}
	var out []TreeEntry
	for _, e := range tree.Entries {
		if e.Type == "tree" {
			out = append(out, TreeEntry{Path: e.Path, SHA: e.SHA})
		}
	}
	return tree.SHA, out, nil
}

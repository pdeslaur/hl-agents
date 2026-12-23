// Package githubpaths finds the folders of GitHub repositories that changed since their last audit, and files what
// the audits find as issues.
//
// An audit agent reports its findings with the tool in the reportfindings package. The microVM is untrusted, so what
// the tool wrote is checked and sanitized again.
package githubpaths

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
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
	PreviousCommit string                   `json:"previousCommit,omitempty"`
	Prior          []reportfindings.Finding `json:"prior,omitempty"`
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
		head, err := s.readHead(ctx, repo, tok)
		if err != nil {
			if errors.Is(err, ErrTreeTruncated) {
				return nil, err
			}
			log.Warn("githubPaths trigger: poll failed", "repo", repo, "err", err)
			errs = append(errs, err)
			continue
		}
		polled = true

		matched, err := ExpandPaths(s.Paths, head.rootSHA, head.trees)
		if err != nil {
			return nil, fmt.Errorf("githubPaths trigger: %w", err)
		}
		for _, pw := range matched {
			label := RunLabel(pw.Path)
			if skip != nil && skip(repo, label) {
				continue
			}
			last := s.lastAudit(repo, pw.Path)
			if last.TreeSHA == pw.TreeSHA {
				continue
			}
			pw.Commit, pw.PreviousCommit = head.commit, last.Commit
			candidates = append(candidates, candidate{
				repo:      repo,
				branch:    head.branch,
				work:      pw,
				auditedAt: last.AuditedAt,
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

	return s.workItem(ctx, best.repo, best.branch, best.work)
}

func (s *Source) workItem(ctx context.Context, repo, branch string, work Work) (*reconcile.WorkItem, error) {
	item := &reconcile.WorkItem{
		Repo:    repo,
		Label:   RunLabel(work.Path),
		Branch:  branch,
		Data:    &work,
		Session: "audits",
	}
	if s.hooks != nil {
		var err error
		if item.Hooks, err = s.hooks(ctx, repo, &work); err != nil {
			return nil, err
		}
	}
	return item, nil
}

// lastAudit returns the last completed audit of path, or the zero Audit when none is known.
func (s *Source) lastAudit(repo, path string) Audit {
	if s.Lookup == nil {
		return Audit{}
	}
	last, _ := s.Lookup(repo, path)
	return last
}

// labelRe matches what RunLabel returns.
var labelRe = regexp.MustCompile(`^path-[A-Za-z0-9_-]+-[0-9a-f]{8}$`)

// Resolver returns the Resolver for the folders of repos that match s.Paths.
func (s *Source) Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver {
	return reconcile.NewResolver(repos, tokenFor, s.resolve)
}

func (s *Source) resolve(ctx context.Context, repo, token, label string) (*reconcile.WorkItem, error) {
	if !labelRe.MatchString(label) {
		return nil, fmt.Errorf("%q is not the label of a folder", label)
	}
	head, err := s.readHead(ctx, repo, token)
	if err != nil {
		return nil, err
	}
	matched, err := ExpandPaths(s.Paths, head.rootSHA, head.trees)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(matched, func(w Work) bool { return RunLabel(w.Path) == label })
	if i < 0 {
		return nil, nil
	}
	work := matched[i]
	last := s.lastAudit(repo, work.Path)
	if last.TreeSHA == work.TreeSHA {
		return nil, nil
	}
	work.Commit, work.PreviousCommit = head.commit, last.Commit
	return s.workItem(ctx, repo, head.branch, work)
}

// repoHead is the last commit of a repository's default branch, with its folders.
type repoHead struct {
	branch  string
	commit  string
	rootSHA string
	trees   []TreeEntry
}

func (s *Source) readHead(ctx context.Context, repo, token string) (repoHead, error) {
	branch, err := s.Client.GetDefaultBranch(ctx, token, repo)
	if err != nil {
		return repoHead{}, err
	}
	commit, err := s.Client.GetBranchCommit(ctx, token, repo, branch)
	if err != nil {
		return repoHead{}, err
	}
	// Asking by the tree's own SHA would change the root folder's saved TreeSHA and audit it again.
	rootSHA, trees, err := s.listTree(ctx, repo, commit, token)
	if err != nil {
		return repoHead{}, err
	}
	return repoHead{branch: branch, commit: commit, rootSHA: rootSHA, trees: trees}, nil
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

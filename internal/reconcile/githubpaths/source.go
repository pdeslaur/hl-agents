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

// Work is the reconciler data exposed as .Data for a githubPaths work item.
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
		return nil, errors.New("githubPaths reconciler: paths must not be empty")
	}
	log := clog.FromContext(ctx)

	var candidates []candidate
	var errs []error
	polled := false

	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn("githubPaths reconciler: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		head, err := reconcile.ReadHead(ctx, s.Client, tok, repo)
		if err != nil {
			if errors.Is(err, reconcile.ErrTreeTruncated) {
				return nil, err
			}
			log.Warn("githubPaths reconciler: poll failed", "repo", repo, "err", err)
			errs = append(errs, err)
			continue
		}
		polled = true

		changed, err := s.changed(repo, head)
		if err != nil {
			return nil, fmt.Errorf("githubPaths reconciler: %w", err)
		}
		for _, c := range changed {
			if skip == nil || !skip(repo, RunLabel(c.work.Path)) {
				candidates = append(candidates, c)
			}
		}
	}

	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("githubPaths reconciler: all repositories failed: %w", errors.Join(errs...))
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	best := slices.MinFunc(candidates, byLastAudit)
	return s.workItem(ctx, best.repo, best.branch, best.work)
}

// candidate is a folder that changed since its last completed audit.
type candidate struct {
	repo      string
	branch    string
	work      Work
	auditedAt time.Time
}

func byLastAudit(a, b candidate) int { return a.auditedAt.Compare(b.auditedAt) }

// changed returns the folders in head that match s.Paths and changed since their last audit, in the order of s.Paths.
func (s *Source) changed(repo string, head reconcile.Head) ([]candidate, error) {
	var trees []TreeEntry
	for _, e := range head.Tree.Entries {
		if e.Type == "tree" {
			trees = append(trees, TreeEntry{Path: e.Path, SHA: e.SHA})
		}
	}
	matched, err := ExpandPaths(s.Paths, head.Tree.SHA, trees)
	if err != nil {
		return nil, err
	}
	var out []candidate
	for _, work := range matched {
		last := s.lastAudit(repo, work.Path)
		if last.TreeSHA == work.TreeSHA {
			continue
		}
		work.Commit, work.PreviousCommit = head.Commit, last.Commit
		out = append(out, candidate{repo: repo, branch: head.Branch, work: work, auditedAt: last.AuditedAt})
	}
	return out, nil
}

// Kinds implements reconcile.Matcher.
func (s *Source) Kinds() reconcile.ItemKinds { return reconcile.ItemKinds{Head: true} }

// Match implements reconcile.Matcher with the changed folders, the one audited longest ago first.
func (s *Source) Match(repo string, items reconcile.Items) ([]string, error) {
	if items.Head == nil {
		return nil, nil
	}
	changed, err := s.changed(repo, *items.Head)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(changed, byLastAudit)
	var keys []string
	for _, c := range changed {
		keys = append(keys, reconcile.ItemKey(repo, RunLabel(c.work.Path)))
	}
	return keys, nil
}

func (s *Source) workItem(ctx context.Context, repo, branch string, work Work) (*reconcile.WorkItem, error) {
	item := &reconcile.WorkItem{
		Repo:    repo,
		Label:   RunLabel(work.Path),
		Branch:  branch,
		Data:    &work,
		Session: "audits",
		Work:    work.Path,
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
		return nil, fmt.Errorf("%q is not the label of a folder: %w", label, reconcile.ErrNotAKey)
	}
	head, err := reconcile.ReadHead(ctx, s.Client, token, repo)
	if err != nil {
		return nil, err
	}
	changed, err := s.changed(repo, head)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(changed, func(c candidate) bool { return RunLabel(c.work.Path) == label })
	if i < 0 {
		return nil, nil
	}
	return s.workItem(ctx, repo, head.Branch, changed[i].work)
}

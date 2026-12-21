package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/findings"
)

// ErrTreeTruncated is returned when GitHub reports a recursive git tree
// response was truncated, so directory SHAs cannot be trusted completely.
var ErrTreeTruncated = errors.New("git tree response truncated")

// PathWork is the trigger data exposed as .Data for a githubPaths work item.
type PathWork struct {
	Path    string             `json:"path"`
	TreeSHA string             `json:"treeSha"`
	Prior   []findings.Finding `json:"prior,omitempty"`
}

// PathAudit records the last completed audit of one repository path.
type PathAudit struct {
	Repo      string    `json:"repo"`
	Path      string    `json:"path"`
	TreeSHA   string    `json:"treeSha"`
	AuditedAt time.Time `json:"auditedAt"`
}

// PathLookup returns the last completed audit for repo and path, if any.
type PathLookup func(repo, path string) (PathAudit, bool)

// TreeEntry is one directory entry from a GitHub git tree response.
type TreeEntry struct {
	Path string
	SHA  string
}

// PathLabel returns a stable, worktree- and branch-safe label for path p.
func PathLabel(p string) string {
	slug := pathSlug(p)
	sum := sha256.Sum256([]byte(p))
	return fmt.Sprintf("path-%s-%x", slug, sum[:4])
}

func pathSlug(p string) string {
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			b.WriteByte(c)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		return "root"
	}
	return s
}

// ExpandPaths matches single-segment glob patterns against directory entries
// from a repository's git tree, deduplicating results while preserving pattern
// order (and sorting matches within each pattern).
func ExpandPaths(patterns []string, rootSHA string, trees []TreeEntry) ([]PathWork, error) {
	cleaned := make([]string, len(patterns))
	for i, pat := range patterns {
		c := strings.Trim(pat, "/")
		if c == "" {
			c = "."
		}
		if c != "." {
			if _, err := path.Match(c, ""); err != nil {
				return nil, fmt.Errorf("invalid path pattern %q: %w", pat, err)
			}
		}
		cleaned[i] = c
	}

	seen := map[string]bool{}
	var out []PathWork
	for _, pat := range cleaned {
		if pat == "." {
			if rootSHA != "" && !seen["."] {
				seen["."] = true
				out = append(out, PathWork{Path: ".", TreeSHA: rootSHA})
			}
			continue
		}
		var matches []PathWork
		for _, e := range trees {
			ok, err := path.Match(pat, e.Path)
			if err != nil {
				return nil, fmt.Errorf("match path pattern %q: %w", pat, err)
			}
			if ok {
				matches = append(matches, PathWork{Path: e.Path, TreeSHA: e.SHA})
			}
		}
		sort.Slice(matches, func(i, j int) bool { return matches[i].Path < matches[j].Path })
		for _, m := range matches {
			if !seen[m.Path] {
				seen[m.Path] = true
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// GitHubPathsSource implements Source by expanding directory path patterns via
// the GitHub Git Trees API, skipping paths whose tree SHA has not changed since
// their last completed audit, and rotating by picking the path audited longest
// ago.
type GitHubPathsSource struct {
	Paths  []string
	Poller *GitHubPoller
	Lookup PathLookup
}

// Next returns the next actionable path across repos as a WorkItem, or
// (nil, nil) when all matching paths are unchanged or skipped.
func (s *GitHubPathsSource) Next(ctx context.Context, repos []string, tokenFor TokenFunc, skip SkipFunc) (*WorkItem, error) {
	if len(s.Paths) == 0 {
		return nil, errors.New("githubPaths trigger: paths must not be empty")
	}
	log := clog.FromContext(ctx)
	poller := s.Poller
	if poller == nil {
		poller = &GitHubPoller{}
	}

	type candidate struct {
		repo      string
		branch    string
		label     string
		work      PathWork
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
		branch, err := poller.defaultBranch(ctx, repo, tok)
		if err != nil {
			log.Warn("githubPaths trigger: get repo failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("get repo %s: %w", repo, err))
			continue
		}
		rootSHA, trees, err := poller.listTree(ctx, repo, branch, tok)
		if err != nil {
			if errors.Is(err, ErrTreeTruncated) {
				return nil, err
			}
			log.Warn("githubPaths trigger: list tree failed", "repo", repo, "branch", branch, "err", err)
			errs = append(errs, fmt.Errorf("list tree %s: %w", repo, err))
			continue
		}
		polled = true

		matched, err := ExpandPaths(s.Paths, rootSHA, trees)
		if err != nil {
			return nil, fmt.Errorf("githubPaths trigger: %w", err)
		}
		for _, pw := range matched {
			label := PathLabel(pw.Path)
			if skip != nil && skip(repo, label) {
				continue
			}
			var auditedAt time.Time
			if s.Lookup != nil {
				if last, ok := s.Lookup(repo, pw.Path); ok {
					if last.TreeSHA == pw.TreeSHA {
						continue
					}
					auditedAt = last.AuditedAt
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
	return &WorkItem{
		Repo:   best.repo,
		Label:  best.label,
		Branch: best.branch,
		Data:   &pw,
	}, nil
}

func (p *GitHubPoller) defaultBranch(ctx context.Context, repo, token string) (string, error) {
	if repo == "" {
		return "", errors.New("repo is required")
	}
	u := p.apiURL() + "/repos/" + repo
	var raw struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return "", err
	}
	if raw.DefaultBranch == "" {
		return "", fmt.Errorf("repo %s has no default_branch", repo)
	}
	return raw.DefaultBranch, nil
}

func (p *GitHubPoller) listTree(ctx context.Context, repo, branch, token string) (string, []TreeEntry, error) {
	u := p.apiURL() + "/repos/" + repo + "/git/trees/" + url.PathEscape(branch) + "?recursive=1"
	var raw struct {
		SHA       string `json:"sha"`
		Truncated bool   `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	if err := p.getJSON(ctx, u, token, &raw); err != nil {
		return "", nil, err
	}
	if raw.Truncated {
		return "", nil, fmt.Errorf("git tree for %s (%s): %w", repo, branch, ErrTreeTruncated)
	}
	out := make([]TreeEntry, 0, len(raw.Tree))
	for _, e := range raw.Tree {
		if e.Type == "tree" {
			out = append(out, TreeEntry{Path: e.Path, SHA: e.SHA})
		}
	}
	return raw.SHA, out, nil
}

// PathStore persists the last completed audit SHA and timestamp per (repo, path)
// in a JSON file.
type PathStore struct {
	mu      sync.Mutex
	path    string
	records map[string]PathAudit
}

func pathAuditKey(repo, p string) string {
	return repo + "\x00" + p
}

// OpenPathStore loads or initializes a PathStore at filePath.
func OpenPathStore(filePath string) (*PathStore, error) {
	s := &PathStore{
		path:    filePath,
		records: map[string]PathAudit{},
	}
	raw, err := os.ReadFile(filePath)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read path audit state %s: %w", filePath, err)
	}
	var list []PathAudit
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse path audit state %s: %w", filePath, err)
	}
	for _, rec := range list {
		s.records[pathAuditKey(rec.Repo, rec.Path)] = rec
	}
	return s, nil
}

// Get returns the last completed audit for repo and p.
func (s *PathStore) Get(repo, p string) (PathAudit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[pathAuditKey(repo, p)]
	return rec, ok
}

// Record persists a completed audit for repo and p with treeSHA at time at.
func (s *PathStore) Record(repo, p, treeSHA string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := pathAuditKey(repo, p)
	old, had := s.records[k]
	s.records[k] = PathAudit{
		Repo:      repo,
		Path:      p,
		TreeSHA:   treeSHA,
		AuditedAt: at.UTC(),
	}
	if err := s.saveLocked(); err != nil {
		if had {
			s.records[k] = old
		} else {
			delete(s.records, k)
		}
		return err
	}
	return nil
}

func (s *PathStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create path audit state dir: %w", err)
	}
	list := make([]PathAudit, 0, len(s.records))
	for _, rec := range s.records {
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Repo != list[j].Repo {
			return list[i].Repo < list[j].Repo
		}
		return list[i].Path < list[j].Path
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write path audit temp file: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("rename path audit state file: %w", err)
	}
	return nil
}

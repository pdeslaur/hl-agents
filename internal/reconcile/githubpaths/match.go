package githubpaths

import (
	"crypto/sha256"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// TreeEntry is one directory entry from a GitHub git tree response.
type TreeEntry struct {
	Path string
	SHA  string
}

// RunLabel returns a stable, worktree- and branch-safe label for path p.
func RunLabel(p string) string {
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

// ExpandPaths returns the directories that match single-segment globs, without duplicates, in pattern order.
func ExpandPaths(patterns []string, rootSHA string, trees []TreeEntry) ([]Work, error) {
	cleaned := make([]string, len(patterns))
	for i, pat := range patterns {
		c := reconcile.CleanPathPattern(pat)
		if c != "." {
			if _, err := path.Match(c, ""); err != nil {
				return nil, fmt.Errorf("invalid path pattern %q: %w", pat, err)
			}
		}
		cleaned[i] = c
	}

	seen := map[string]bool{}
	var out []Work
	for _, pat := range cleaned {
		if pat == "." {
			if rootSHA != "" && !seen["."] {
				seen["."] = true
				out = append(out, Work{Path: ".", TreeSHA: rootSHA})
			}
			continue
		}
		var matches []Work
		for _, e := range trees {
			ok, err := path.Match(pat, e.Path)
			if err != nil {
				return nil, fmt.Errorf("match path pattern %q: %w", pat, err)
			}
			if ok {
				matches = append(matches, Work{Path: e.Path, TreeSHA: e.SHA})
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

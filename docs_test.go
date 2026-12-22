package agents

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"
)

// expiring matches text that ties a docs page to a moment in time: version
// numbers, and words that are only true for a while.
var expiring = regexp.MustCompile(`(?i)\bv\d+\.\d+|\b(newer than|as of|currently|recently|previously|as before|coming soon|at the moment|not yet supported|no longer supported)\b`)

// TestDocsAreEvergreen enforces the "Evergreen pages" rules of docs/STYLE.md.
// Fenced code blocks are skipped, because commands and output can hold
// versions.
func TestDocsAreEvergreen(t *testing.T) {
	pages := os.DirFS("docs/content")
	err := fs.WalkDir(pages, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		raw, err := fs.ReadFile(pages, p)
		if err != nil {
			return err
		}
		inCode := false
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inCode = !inCode
				continue
			}
			if inCode {
				continue
			}
			if found := expiring.FindString(line); found != "" {
				t.Errorf("docs/content/%s:%d: %q goes out of date, see \"Evergreen pages\" in docs/STYLE.md", p, i+1, found)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestDocsURLs enforces that every published URL in docs/urls.txt resolves to
// either a page or a Hugo alias, every page is listed in docs/urls.txt, and no
// alias collides with a page or another alias.
func TestDocsURLs(t *testing.T) {
	raw, err := os.ReadFile("docs/urls.txt")
	if err != nil {
		t.Fatal(err)
	}
	known := parseURLList(string(raw))
	for _, msg := range checkDocsURLs(os.DirFS("docs/content"), known) {
		t.Error(msg)
	}
}

func TestCheckDocsURLs(t *testing.T) {
	tests := []struct {
		name      string
		files     fstest.MapFS
		known     []string
		wantError string
	}{
		{
			name: "valid pages",
			files: fstest.MapFS{
				"_index.md":        {Data: []byte("---\ntitle: Home\n---\n")},
				"guides/_index.md": {Data: []byte("---\n---\n")},
				"guides/task.md":   {Data: []byte("---\ntitle: Task\n---\n")},
			},
			known: []string{"/", "/guides/", "/guides/task/"},
		},
		{
			name: "removed page without redirect",
			files: fstest.MapFS{
				"_index.md": {Data: []byte("---\ntitle: Home\n---\n")},
			},
			known:     []string{"/", "/guides/old/"},
			wantError: `published URL "/guides/old/" has no page or alias`,
		},
		{
			name: "removed page with alias",
			files: fstest.MapFS{
				"_index.md":      {Data: []byte("---\ntitle: Home\n---\n")},
				"learn/moved.md": {Data: []byte("---\ntitle: Moved\naliases:\n  - /guides/old/\n---\n")},
			},
			known: []string{"/", "/guides/old/", "/learn/moved/"},
		},
		{
			name: "removed page with alias without trailing slash",
			files: fstest.MapFS{
				"_index.md":      {Data: []byte("---\ntitle: Home\n---\n")},
				"learn/moved.md": {Data: []byte("---\ntitle: Moved\naliases: [/guides/old]\n---\n")},
			},
			known: []string{"/", "/guides/old/", "/learn/moved/"},
		},
		{
			name: "unlisted page",
			files: fstest.MapFS{
				"_index.md":    {Data: []byte("---\ntitle: Home\n---\n")},
				"learn/new.md": {Data: []byte("---\ntitle: New\n---\n")},
			},
			known:     []string{"/"},
			wantError: `page learn/new.md ("/learn/new/") is missing from docs/urls.txt`,
		},
		{
			name: "alias matches existing page",
			files: fstest.MapFS{
				"_index.md":    {Data: []byte("---\ntitle: Home\n---\n")},
				"guides/a.md":  {Data: []byte("---\ntitle: A\n---\n")},
				"learn/new.md": {Data: []byte("---\ntitle: New\naliases: [/guides/a/]\n---\n")},
			},
			known:     []string{"/", "/guides/a/", "/learn/new/"},
			wantError: `alias "/guides/a/" in learn/new.md matches existing page guides/a.md`,
		},
		{
			name: "duplicate alias across two pages",
			files: fstest.MapFS{
				"_index.md":  {Data: []byte("---\ntitle: Home\n---\n")},
				"learn/a.md": {Data: []byte("---\ntitle: A\naliases: [/guides/old/]\n---\n")},
				"learn/b.md": {Data: []byte("---\ntitle: B\naliases: [/guides/old/]\n---\n")},
			},
			known:     []string{"/", "/guides/old/", "/learn/a/", "/learn/b/"},
			wantError: `alias "/guides/old/" is claimed by both learn/a.md and learn/b.md`,
		},
		{
			name: "relative alias without leading slash",
			files: fstest.MapFS{
				"_index.md":  {Data: []byte("---\ntitle: Home\n---\n")},
				"learn/a.md": {Data: []byte("---\ntitle: A\naliases: [guides/old/]\n---\n")},
			},
			known:     []string{"/", "/learn/a/"},
			wantError: `learn/a.md: alias "guides/old/" must start with '/'`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := checkDocsURLs(tc.files, tc.known)
			if tc.wantError == "" {
				if len(errs) != 0 {
					t.Fatalf("unexpected errors: %v", errs)
				}
				return
			}
			for _, msg := range errs {
				if strings.Contains(msg, tc.wantError) {
					return
				}
			}
			t.Fatalf("expected error containing %q, got %v", tc.wantError, errs)
		})
	}
}

type docFrontMatter struct {
	Aliases []string `yaml:"aliases"`
}

func parseURLList(raw string) []string {
	var urls []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		urls = append(urls, line)
	}
	return urls
}

func checkDocsURLs(content fs.FS, known []string) []string {
	var errs []string
	pages := make(map[string]string)   // url -> file path
	aliases := make(map[string]string) // alias url -> file path

	err := fs.WalkDir(content, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		u := pageURL(p)
		if prev, dup := pages[u]; dup {
			errs = append(errs, fmt.Sprintf("URL %q is generated by both %s and %s", u, prev, p))
		} else {
			pages[u] = p
		}

		raw, err := fs.ReadFile(content, p)
		if err != nil {
			return err
		}
		fm, err := parseFrontMatter(string(raw))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		for _, a := range fm.Aliases {
			norm, err := normalizeDocURL(a)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: alias %v", p, err))
				continue
			}
			if prev, dup := aliases[norm]; dup {
				errs = append(errs, fmt.Sprintf("alias %q is claimed by both %s and %s", norm, prev, p))
				continue
			}
			aliases[norm] = p
		}
		return nil
	})
	if err != nil {
		return append(errs, err.Error())
	}

	aliasKeys := make([]string, 0, len(aliases))
	for a := range aliases {
		aliasKeys = append(aliasKeys, a)
	}
	slices.Sort(aliasKeys)
	for _, a := range aliasKeys {
		if pageFile, exists := pages[a]; exists {
			errs = append(errs, fmt.Sprintf("alias %q in %s matches existing page %s", a, aliases[a], pageFile))
		}
	}

	knownSet := make(map[string]bool, len(known))
	for _, raw := range known {
		u, err := normalizeDocURL(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("docs/urls.txt: %v", err))
			continue
		}
		if knownSet[u] {
			errs = append(errs, fmt.Sprintf("docs/urls.txt: duplicate URL %q", u))
			continue
		}
		knownSet[u] = true
		if _, ok := pages[u]; !ok {
			if _, aliased := aliases[u]; !aliased {
				errs = append(errs, fmt.Sprintf("published URL %q has no page or alias; add an alias on the replacement page (see docs/STYLE.md)", u))
			}
		}
	}

	pageKeys := make([]string, 0, len(pages))
	for u := range pages {
		pageKeys = append(pageKeys, u)
	}
	slices.Sort(pageKeys)
	for _, u := range pageKeys {
		if !knownSet[u] {
			errs = append(errs, fmt.Sprintf("page %s (%q) is missing from docs/urls.txt", pages[u], u))
		}
	}

	return errs
}

func pageURL(relPath string) string {
	dir, base := path.Split(relPath)
	switch base {
	case "_index.md", "index.md":
		if dir == "" {
			return "/"
		}
		return "/" + dir
	default:
		name := strings.TrimSuffix(base, ".md")
		return "/" + dir + name + "/"
	}
}

func normalizeDocURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if !strings.HasPrefix(u, "/") {
		return "", fmt.Errorf("%q must start with '/'", raw)
	}
	u = path.Clean(u)
	if u != "/" {
		u += "/"
	}
	return u, nil
}

func parseFrontMatter(raw string) (docFrontMatter, error) {
	var fm docFrontMatter
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return fm, nil
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "---" || trimmed == "..." {
			end = i
			break
		}
	}
	if end == -1 {
		return fm, fmt.Errorf("unterminated YAML front matter")
	}
	body := strings.Join(lines[1:end], "\n")
	if err := yaml.Unmarshal([]byte(body), &fm); err != nil {
		return fm, fmt.Errorf("invalid YAML front matter: %w", err)
	}
	return fm, nil
}

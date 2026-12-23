package repotest

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"unicode"
)

var (
	docLink     = regexp.MustCompile("\\]\\(([^)\\s{]+)|\\{\\{[<%]\\s*(?:rel)?ref\\s+[\"`]?([^\"`\\s]+)")
	docLinkText = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	docCustomID = regexp.MustCompile(`\s*\{#([^}\s]+)\}$`)
)

// TestDocsLinks checks the headings that links point to. Hugo only checks the pages.
func TestDocsLinks(t *testing.T) {
	for _, msg := range checkDocsLinks(os.DirFS("../../docs/content")) {
		t.Error("docs/content/" + msg)
	}
}

func TestCheckDocsLinks(t *testing.T) {
	const target = "---\n# Front matter\ntitle: Target\n---\n\n## `POST /interactive`\n\n## Open egress, and `allowHosts`\n\n## Same\n\n## Same\n\n## Renamed {#old-name}\n\n```bash\n# Not a heading\n```\n"
	tests := map[string]struct {
		page string
		want string
	}{
		"heading on another page":       {page: `[a]({{< relref "/guides/target#post-interactive" >}})`},
		"heading with punctuation":      {page: `[a]({{< relref "/guides/target#open-egress-and-allowhosts" >}})`},
		"repeated heading":              {page: `[a]({{< relref "/guides/target#same-1" >}})`},
		"heading with its own ID":       {page: `[a]({{< relref "/guides/target#old-name" >}})`},
		"heading on a relative page":    {page: `[a]({{< relref "../guides/target#same" >}})`},
		"heading on a section page":     {page: `[a]({{< relref "/guides#tasks" >}})`},
		"heading on the same page":      {page: "[a](#below)\n\n## Below"},
		"page without a heading":        {page: `[a]({{< relref "/guides/target" >}})`},
		"another site":                  {page: `[a](https://example.com/page#heading)`},
		"link in a code block":          {page: "```markdown\n[a](#nowhere)\n```"},
		"missing on another page":       {page: "\n" + `[a]({{< relref "/guides/target#interactive-runs" >}})`, want: `learn/page.md:2: link to "/guides/target#interactive-runs"`},
		"missing on the same page":      {page: "## Above\n\n[a](#below)", want: `learn/page.md:3: link to "#below"`},
		"second link on a line":         {page: "## A\n[a](#a) and [b](#b)", want: `learn/page.md:2: link to "#b"`},
		"comment in a code block":       {page: `[a]({{< relref "/guides/target#not-a-heading" >}})`, want: "no such heading"},
		"comment in the front matter":   {page: `[a]({{< relref "/guides/target#front-matter" >}})`, want: "no such heading"},
		"heading on a page that's gone": {page: `[a]({{< relref "/guides/gone#same" >}})`, want: "no such page"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			errs := checkDocsLinks(fstest.MapFS{
				"guides/_index.md": {Data: []byte("## Tasks\n")},
				"guides/target.md": {Data: []byte(target)},
				"learn/page.md":    {Data: []byte(tc.page)},
			})
			wantDocErrors(t, errs, tc.want)
		})
	}
}

// wantDocErrors checks for exactly one error that contains want, or for none when want is empty.
func wantDocErrors(t *testing.T, errs []string, want string) {
	t.Helper()
	if want == "" {
		if len(errs) != 0 {
			t.Errorf("errors = %q, want none", errs)
		}
		return
	}
	if len(errs) != 1 || !strings.Contains(errs[0], want) {
		t.Errorf("errors = %q, want one containing %q", errs, want)
	}
}

func checkDocsLinks(content fs.FS) []string {
	pages, err := readDocPages(content)
	if err != nil {
		return []string{err.Error()}
	}
	headings := make(map[string]map[string]bool) // page URL -> heading IDs
	for _, page := range pages {
		headings[pageURL(page.path)] = headingIDs(page)
	}

	var errs []string
	for _, page := range pages {
		for _, line := range page.lines {
			for _, m := range docLink.FindAllStringSubmatch(line.text, -1) {
				link := m[1] + m[2]
				target, id, ok := strings.Cut(link, "#")
				if !ok || strings.Contains(target, ":") {
					continue
				}
				u := pageURL(page.path)
				if target != "" {
					if !strings.HasPrefix(target, "/") {
						target = "/" + path.Join(path.Dir(page.path), target)
					}
					u = strings.TrimSuffix(path.Clean(target), "/") + "/"
				}
				ids, ok := headings[u]
				switch {
				case !ok:
					errs = append(errs, fmt.Sprintf("%s:%d: link to %q: no such page", page.path, line.number, link))
				case !ids[id]:
					errs = append(errs, fmt.Sprintf("%s:%d: link to %q: no such heading", page.path, line.number, link))
				}
			}
		}
	}
	return errs
}

// headingIDs returns the IDs that Hugo gives the page's headings.
func headingIDs(page docPage) map[string]bool {
	ids := make(map[string]bool)
	for _, line := range page.lines {
		m := docHeading.FindStringSubmatch(line.text)
		if m == nil {
			continue
		}
		if custom := docCustomID.FindStringSubmatch(m[1]); custom != nil {
			ids[custom[1]] = true
			continue
		}
		base := strings.Map(func(r rune) rune {
			switch {
			case unicode.IsLetter(r), unicode.IsDigit(r), r == '_', r == '-':
				return unicode.ToLower(r)
			case r == ' ':
				return '-'
			}
			return -1
		}, docLinkText.ReplaceAllString(m[1], "$1"))
		id := base
		for n := 1; ids[id]; n++ {
			id = fmt.Sprintf("%s-%d", base, n)
		}
		ids[id] = true
	}
	return ids
}

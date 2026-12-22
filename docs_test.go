package agents

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// expiring matches text that ties a docs page to a moment in time: version
// numbers, and words that are only true for a while.
var expiring = regexp.MustCompile(`(?i)\bv\d+\.\d+|\b(newer than|as of|currently|recently|previously|as before|coming soon|at the moment|not yet supported|no longer supported)\b`)

// TestDocsAreEvergreen enforces the "Evergreen pages" rules of docs/STYLE.md.
// Fenced code blocks are skipped, because commands and output can hold
// versions.
func TestDocsAreEvergreen(t *testing.T) {
	pages := os.DirFS("docs/content")
	err := fs.WalkDir(pages, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		raw, err := fs.ReadFile(pages, path)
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
				t.Errorf("docs/content/%s:%d: %q goes out of date, see \"Evergreen pages\" in docs/STYLE.md", path, i+1, found)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

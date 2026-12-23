package reconcile

import "testing"

func TestMatchesPath(t *testing.T) {
	for name, tc := range map[string]struct {
		patterns []string
		file     string
		want     bool
	}{
		"file in a match":              {[]string{"internal/*"}, "internal/github/pulls.go", true},
		"file in a subfolder":          {[]string{"internal/*"}, "internal/github/githubtest/graphql.go", true},
		"file itself":                  {[]string{"internal/*"}, "internal/doc.go", true},
		"exact folder":                 {[]string{"cmd"}, "cmd/hl/main.go", true},
		"second pattern":               {[]string{"cmd/*", "docs"}, "docs/index.md", true},
		"slashes around the pattern":   {[]string{"/cmd/"}, "cmd/hl/main.go", true},
		"whole repository":             {[]string{"."}, "docs/index.md", true},
		"slash":                        {[]string{"/"}, "README.md", true},
		"other folder":                 {[]string{"internal/*", "cmd/*"}, "docs/index.md", false},
		"folder with the same prefix":  {[]string{"cmd"}, "cmdline/main.go", false},
		"folder of that name deeper":   {[]string{"cmd"}, "tools/cmd/main.go", false},
		"star at the root":             {[]string{"*.md"}, "README.md", true},
		"star doesn't match root file": {[]string{"*/*"}, "README.md", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := MatchesPath(tc.patterns, tc.file); err != nil || got != tc.want {
				t.Errorf("MatchesPath(%q, %q) = %v, %v, want %v", tc.patterns, tc.file, got, err, tc.want)
			}
		})
	}
	if _, err := MatchesPath([]string{"cmd/["}, "a.go"); err == nil {
		t.Error("MatchesPath() with an invalid pattern: err = nil, want one")
	}
}

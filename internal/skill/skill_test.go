package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		skills Skills
		want   string
	}{
		"none":            {nil, ""},
		"one":             {Skills{"issue-format": {"SKILL.md": "x", "reference.md": "y"}}, ""},
		"no SKILL.md":     {Skills{"issue": {"README.md": "x"}}, `skill "issue" has no SKILL.md`},
		"slash in name":   {Skills{"a/b": {"SKILL.md": "x"}}, `"a/b" is not a plain name`},
		"dot dot":         {Skills{"..": {"SKILL.md": "x"}}, `".." is not a plain name`},
		"dot dot inside":  {Skills{"a..b": {"SKILL.md": "x"}}, `"a..b" is not a plain name`},
		"leading dot":     {Skills{".hidden": {"SKILL.md": "x"}}, `".hidden" is not a plain name`},
		"empty name":      {Skills{"": {"SKILL.md": "x"}}, `"" is not a plain name`},
		"colon":           {Skills{"a:b": {"SKILL.md": "x"}}, `"a:b" is not a plain name`},
		"file with slash": {Skills{"issue": {"SKILL.md": "x", "../x": "y"}}, `skill "issue": file "../x" is not a plain name`},
		"file dot":        {Skills{"issue": {"SKILL.md": "x", ".env": "y"}}, `file ".env" is not a plain name`},
		"too large":       {Skills{"big": {"SKILL.md": strings.Repeat("x", MaxSize), "b.md": "y"}}, `skill "big" is 262145 bytes`},
		"at the limit":    {Skills{"big": {"SKILL.md": strings.Repeat("x", MaxSize)}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(tc.skills)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestWrite(t *testing.T) {
	root := filepath.Join(t.TempDir(), "skills")
	dir, err := Write(root, "run-1-", Skills{
		"issue": {"SKILL.md": "Write issues like this.", "example.md": "An example"},
		"pr":    {"SKILL.md": "Open PRs like this."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != root || !strings.HasPrefix(filepath.Base(dir), "run-1-") {
		t.Errorf("dir = %q, want one under %q", dir, root)
	}
	for file, want := range map[string]string{
		"issue/SKILL.md":   "Write issues like this.",
		"issue/example.md": "An example",
		"pr/SKILL.md":      "Open PRs like this.",
	} {
		got, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", file, got, err, want)
		}
	}
	if st, err := os.Stat(root); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("root mode = %v, %v; want 0700", st.Mode(), err)
	}
}

func TestWriteRejectsInvalid(t *testing.T) {
	root := t.TempDir()
	if _, err := Write(root, "run-", Skills{"issue": {"notes.md": "x"}}); err == nil {
		t.Fatal("Write() without SKILL.md succeeded")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("Write() left %d entries behind", len(entries))
	}
}

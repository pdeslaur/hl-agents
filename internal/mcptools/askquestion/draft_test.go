package askquestion

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestReadJSON(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, JSONFileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("no question", func(t *testing.T) {
		got, err := ReadJSON(t.TempDir())
		if err != nil || got != nil {
			t.Fatalf("ReadJSON() = %+v, %v", got, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		got, err := ReadJSON(write(t, `{"question": " Which flag? ", "options": [" --foo", "--bar "], "recommendation": 2}`))
		if err != nil {
			t.Fatal(err)
		}
		want := Draft{Question: "Which flag?", Options: []string{"--foo", "--bar"}, Recommendation: 2}
		if got.Question != want.Question || !slices.Equal(got.Options, want.Options) || got.Recommendation != want.Recommendation {
			t.Fatalf("ReadJSON() = %+v, want %+v", got, want)
		}
	})
	for name, content := range map[string]string{
		"malformed":               `{"question": "Which flag?", "options": ["a", "b"`,
		"empty file":              ``,
		"not an object":           `["a", "b"]`,
		"unknown field":           `{"question": "Q?", "options": ["a", "b"], "recommendation": 1, "issue": 7}`,
		"trailing data":           `{"question": "Q?", "options": ["a", "b"], "recommendation": 1} {}`,
		"empty question":          `{"question": " ", "options": ["a", "b"], "recommendation": 1}`,
		"one option":              `{"question": "Q?", "options": ["a"], "recommendation": 1}`,
		"too many options":        `{"question": "Q?", "options": ["a", "b", "c", "d", "e", "f"], "recommendation": 1}`,
		"empty option":            `{"question": "Q?", "options": ["a", " "], "recommendation": 1}`,
		"multi-line option":       `{"question": "Q?", "options": ["a", "b\nc"], "recommendation": 1}`,
		"long option":             `{"question": "Q?", "options": ["a", "` + strings.Repeat("b", MaxOptionSize+1) + `"], "recommendation": 1}`,
		"no recommendation":       `{"question": "Q?", "options": ["a", "b"]}`,
		"recommendation too high": `{"question": "Q?", "options": ["a", "b"], "recommendation": 3}`,
		"invalid utf-8":           "{\"question\": \"\xff\", \"options\": [\"a\", \"b\"], \"recommendation\": 1}",
		"option not a string":     `{"question": "Q?", "options": ["a", 2], "recommendation": 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadJSON(write(t, content)); err == nil {
				t.Fatalf("ReadJSON() = %+v, want an error", got)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(secret, []byte(`{"question": "Q?", "options": ["a", "b"], "recommendation": 1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, JSONFileName)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadJSON(dir); err == nil {
			t.Fatalf("ReadJSON() followed a symlink: %+v", got)
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(dir, JSONFileName), 0o600); err != nil {
			t.Skip(err)
		}
		if got, err := ReadJSON(dir); err == nil {
			t.Fatalf("ReadJSON() of a fifo = %+v, want an error", got)
		}
	})
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, JSONFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadJSON(dir); err == nil {
			t.Fatalf("ReadJSON() of a directory = %+v, want an error", got)
		}
	})
	t.Run("too large", func(t *testing.T) {
		dir := write(t, `{"question": "`+strings.Repeat("a", MaxSize)+`", "options": ["a", "b"], "recommendation": 1}`)
		if _, err := ReadJSON(dir); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadJSON() err = %v, want ErrTooLarge", err)
		}
	})
}

func TestDraftSanitize(t *testing.T) {
	got, err := Draft{Question: "cc @admin", Options: []string{"ask @octocat", "<!-- hide -->"}, Recommendation: 1}.Sanitize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Question != "cc @\u200badmin" || got.Options[0] != "ask @\u200boctocat" || got.Options[1] != "&lt;!-- hide -->" || got.Recommendation != 1 {
		t.Fatalf("Sanitize() = %+v", got)
	}
	if _, err := (Draft{Question: "Q?", Options: []string{"a", "\x00"}}).Sanitize(); err == nil {
		t.Fatal("Sanitize() kept an option left empty")
	}
	if !(Draft{Question: "Q?", Options: []string{"a", "use tok-x"}}).ContainsFunc(func(s string) bool { return strings.Contains(s, "tok-x") }) {
		t.Fatal("ContainsFunc() missed an option")
	}
}

func TestInstructions(t *testing.T) {
	for _, want := range []string{Name, "## Decisions", "secrets"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("Instructions don't mention %q", want)
		}
	}
	// The mechanics are in the tool's description, not the system prompt.
	for _, unwanted := range []string{JSONFileName, GuestDir, "rename"} {
		if strings.Contains(Instructions, unwanted) {
			t.Errorf("Instructions mention %q", unwanted)
		}
	}
}

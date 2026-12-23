package reportfindings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

func TestReadJSON(t *testing.T) {
	write := func(t *testing.T, content []byte) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, JSONFileName), content, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	t.Run("missing file", func(t *testing.T) {
		got, err := ReadJSON(t.TempDir())
		if err != nil || got != nil {
			t.Fatalf("ReadJSON() = %+v, %v, want nil, nil", got, err)
		}
	})

	t.Run("empty findings list", func(t *testing.T) {
		got, err := ReadJSON(write(t, []byte(`{"findings": []}`)))
		if err != nil || len(got) != 0 {
			t.Fatalf("ReadJSON() = %+v, %v, want empty slice", got, err)
		}
	})

	t.Run("valid file", func(t *testing.T) {
		raw := `{
			"findings": [
				{
					"id": "question-readuntrusted-dup",
					"title": "  Deduplicate readUntrusted helper  ",
					"body": "Two packages open untrusted files the same way.\nConsider sharing it.",
					"path": "internal/question"
				},
				{
					"id": "a0",
					"title": "Repo-wide finding",
					"body": "No path set."
				}
			]
		}`
		got, err := ReadJSON(write(t, []byte(raw)))
		if err != nil {
			t.Fatalf("ReadJSON() err = %v", err)
		}
		want := []Finding{
			{
				ID:    "question-readuntrusted-dup",
				Title: "Deduplicate readUntrusted helper",
				Body:  "Two packages open untrusted files the same way.\nConsider sharing it.",
				Path:  "internal/question",
			},
			{
				ID:    "a0",
				Title: "Repo-wide finding",
				Body:  "No path set.",
			},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("ReadJSON() =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("sanitizes mentions, comments, and control chars", func(t *testing.T) {
		raw := `{
			"findings": [
				{
					"id": "sanitize-check",
					"title": "Notify @octocat <!-- hidden --> \u0000title",
					"body": "Ping @org/team and &#64;admin\r\n<!-- secret -->\u001b[31m",
					"path": "pkg/@scope/<!--x-->"
				}
			]
		}`
		got, err := ReadJSON(write(t, []byte(raw)))
		if err != nil {
			t.Fatalf("ReadJSON() err = %v", err)
		}
		want := []Finding{
			{
				ID:    "sanitize-check",
				Title: "Notify @\u200boctocat &lt;!-- hidden --> title",
				Body:  "Ping @\u200borg/team and &amp;#64;admin\n&lt;!-- secret -->[31m",
				Path:  "pkg/@\u200bscope/&lt;!--x-->",
			},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("ReadJSON() =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(secret, []byte(`{"findings": []}`), 0o600); err != nil {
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
		if _, err := ReadJSON(dir); err == nil {
			t.Fatal("ReadJSON() read a fifo")
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, JSONFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadJSON(dir); err == nil {
			t.Fatal("ReadJSON() read a directory")
		}
	})

	t.Run("oversized", func(t *testing.T) {
		buf := make([]byte, MaxSize+1)
		for i := range buf {
			buf[i] = ' '
		}
		if _, err := ReadJSON(write(t, buf)); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadJSON() err = %v, want ErrTooLarge", err)
		}
	})

	t.Run("invalid utf-8", func(t *testing.T) {
		if _, err := ReadJSON(write(t, []byte{0xff, 0xfe})); err == nil {
			t.Fatal("ReadJSON() accepted invalid UTF-8")
		}
	})

	t.Run("too many findings", func(t *testing.T) {
		list := make([]Finding, MaxFindings+1)
		for i := range list {
			list[i] = Finding{
				ID:    fmt.Sprintf("finding-%d", i),
				Title: "Title",
				Body:  "Body",
			}
		}
		raw, err := json.Marshal(struct {
			Findings []Finding `json:"findings"`
		}{Findings: list})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ReadJSON(write(t, raw)); err == nil {
			t.Fatalf("ReadJSON() accepted %d findings, want error", len(list))
		}
	})

	invalidCases := map[string]string{
		"malformed json":   `{"findings": [`,
		"empty file":       ``,
		"null":             `null`,
		"missing findings": `{}`,
		"null findings":    `{"findings": null}`,
		"unknown field":    `{"findings": [], "extra": 1}`,
		"unknown entry":    `{"findings": [{"id": "a", "title": "t", "body": "b", "severity": "high"}]}`,
		"trailing data":    `{"findings": []} {}`,
		"duplicate id":     `{"findings": [{"id": "dup", "title": "t1", "body": "b1"}, {"id": "dup", "title": "t2", "body": "b2"}]}`,
		"empty id":         `{"findings": [{"id": "", "title": "t", "body": "b"}]}`,
		"uppercase id":     `{"findings": [{"id": "BadID", "title": "t", "body": "b"}]}`,
		"leading hyphen":   `{"findings": [{"id": "-bad", "title": "t", "body": "b"}]}`,
		"underscore id":    `{"findings": [{"id": "bad_id", "title": "t", "body": "b"}]}`,
		"slash in id":      `{"findings": [{"id": "a/b", "title": "t", "body": "b"}]}`,
		"id too long":      `{"findings": [{"id": "` + strings.Repeat("a", 65) + `", "title": "t", "body": "b"}]}`,
		"empty title":      `{"findings": [{"id": "a", "title": "   ", "body": "b"}]}`,
		"control title":    `{"findings": [{"id": "a", "title": "\u0000", "body": "b"}]}`,
		"multiline title":  `{"findings": [{"id": "a", "title": "line1\nline2", "body": "b"}]}`,
		"oversized title":  `{"findings": [{"id": "a", "title": "` + strings.Repeat("t", untrusted.MaxTitleSize+1) + `", "body": "b"}]}`,
		"empty body":       `{"findings": [{"id": "a", "title": "t", "body": "  \n "}]}`,
		"oversized body":   `{"findings": [{"id": "a", "title": "t", "body": "` + strings.Repeat("b", untrusted.MaxBodySize+1) + `"}]}`,
		"multiline path":   `{"findings": [{"id": "a", "title": "t", "body": "b", "path": "a\nb"}]}`,
		"oversized path":   `{"findings": [{"id": "a", "title": "t", "body": "b", "path": "` + strings.Repeat("p", untrusted.MaxPathSize+1) + `"}]}`,
	}
	for name, content := range invalidCases {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadJSON(write(t, []byte(content))); err == nil {
				t.Fatalf("ReadJSON() = %+v, want error", got)
			}
		})
	}
}

func TestReadJSONErrors(t *testing.T) {
	entry := func(title, body, path string) string {
		return fmt.Sprintf(`{"findings": [{"id": "missing-lock", "title": %q, "body": %q, "path": %q}]}`, title, body, path)
	}
	for _, tt := range []struct {
		name    string
		content string
		want    string
	}{
		{"malformed json", `{"findings": [`, "parse findings.json: unexpected EOF"},
		{"unknown field", `{"findings": [], "extra": 1}`, `parse findings.json: json: unknown field "extra"`},
		{"trailing data", `{"findings": []} {}`, "parse findings.json: data after the object"},
		{"empty title", entry(" ", "b", ""), `finding "missing-lock" has an empty title`},
		{"multi-line title", entry("a\nb", "b", ""), `finding "missing-lock" has a multi-line title`},
		{"long title", entry(strings.Repeat("t", 257), "b", ""), `finding "missing-lock" title is longer than 256 bytes`},
		{"empty body", entry("t", " ", ""), `finding "missing-lock" has an empty body`},
		{"long body", entry("t", strings.Repeat("b", 32769), ""), `finding "missing-lock" body is longer than 32768 bytes`},
		{"multi-line path", entry("t", "b", "a\nb"), `finding "missing-lock" has a multi-line path`},
		{"long path", entry("t", "b", strings.Repeat("p", 513)), `finding "missing-lock" path is longer than 512 bytes`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, JSONFileName), []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadJSON(dir); err == nil || err.Error() != tt.want {
				t.Fatalf("ReadJSON() err = %v, want %s", err, tt.want)
			}
		})
	}
}

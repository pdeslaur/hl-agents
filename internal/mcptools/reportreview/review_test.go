package reportreview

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

func writeReviewFile(t *testing.T, content []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), content, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReadFile(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		got, err := ReadFile(t.TempDir(), "ghs_secret")
		if err != nil || got != nil {
			t.Fatalf("ReadFile() = %+v, %v, want nil, nil", got, err)
		}
	})

	t.Run("empty findings", func(t *testing.T) {
		got, err := ReadFile(writeReviewFile(t, []byte(`{"summary": "Looks good.", "findings": []}`)), "ghs_secret")
		if err != nil {
			t.Fatalf("ReadFile() err = %v", err)
		}
		if got.Summary != "Looks good." || len(got.Findings) != 0 {
			t.Fatalf("ReadFile() = %+v, want empty findings with summary", got)
		}
	})

	t.Run("valid findings with sanitization and path normalization", func(t *testing.T) {
		raw := `{
			"summary": "  Found @octocat <!-- comment --> issues  ",
			"findings": [
				{
					"title": "  Nil pointer dereference  ",
					"body": "Check err before dereferencing.\r\nPing @org/team <!-- hidden -->\u0000",
					"path": "./internal/review/review.go",
					"line": 42,
					"blocking": true
				},
				{
					"title": "Consider adding a comment",
					"body": "Explain why this cap is 50.",
					"path": "internal/review/review.go",
					"line": 10
				}
			]
		}`
		got, err := ReadFile(writeReviewFile(t, []byte(raw)), "ghs_secret")
		if err != nil {
			t.Fatalf("ReadFile() err = %v", err)
		}
		if got.Summary != "Found @\u200boctocat &lt;!-- comment --> issues" {
			t.Fatalf("Summary = %q", got.Summary)
		}
		wantFindings := []Finding{
			{
				Title:    "Nil pointer dereference",
				Body:     "Check err before dereferencing.\nPing @\u200borg/team &lt;!-- hidden -->",
				Path:     "internal/review/review.go",
				Line:     42,
				Blocking: true,
			},
			{
				Title: "Consider adding a comment",
				Body:  "Explain why this cap is 50.",
				Path:  "internal/review/review.go",
				Line:  10,
			},
		}
		if !slices.Equal(got.Findings, wantFindings) {
			t.Fatalf("Findings =\n%+v\nwant\n%+v", got.Findings, wantFindings)
		}
	})

	t.Run("symlink refused", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(target, []byte(`{"findings": []}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFile(dir, "")
		if err == nil || got != nil {
			t.Fatalf("ReadFile() followed a symlink: %+v, %v", got, err)
		}
		if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), target) {
			t.Fatalf("error leaked host path: %v", err)
		}
	})

	t.Run("fifo refused", func(t *testing.T) {
		dir := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(dir, FileName), 0o600); err != nil {
			t.Skip(err)
		}
		if _, err := ReadFile(dir, ""); err == nil {
			t.Fatal("ReadFile() read a fifo")
		}
	})

	t.Run("directory refused", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(dir, ""); err == nil {
			t.Fatal("ReadFile() read a directory")
		}
	})

	t.Run("oversized refused", func(t *testing.T) {
		buf := make([]byte, MaxSize+1)
		for i := range buf {
			buf[i] = ' '
		}
		if _, err := ReadFile(writeReviewFile(t, buf), ""); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadFile() err = %v, want ErrTooLarge", err)
		}
	})

	t.Run("invalid utf-8 refused", func(t *testing.T) {
		if _, err := ReadFile(writeReviewFile(t, []byte{0xff, 0xfe}), ""); err == nil {
			t.Fatal("ReadFile() accepted invalid UTF-8")
		}
	})

	t.Run("token in file refused", func(t *testing.T) {
		const secret = "ghs_superSecretToken12345"
		cases := map[string]string{
			"in body":                 fmt.Sprintf(`{"findings": [{"title": "Leak", "body": "token is %s"}]}`, secret),
			"in title":                fmt.Sprintf(`{"findings": [{"title": "Leak %s", "body": "details"}]}`, secret),
			"in summary":              fmt.Sprintf(`{"summary": "using %s", "findings": []}`, secret),
			"in path":                 fmt.Sprintf(`{"findings": [{"title": "t", "body": "b", "path": "a/%s/b.go"}]}`, secret),
			"in invalid json":         fmt.Sprintf(`not json %s`, secret),
			"json escaped":            `{"findings": [{"title": "Leak", "body": "\u0067hs_superSecretToken12345"}]}`,
			"control character in it": `{"findings": [{"title": "Leak", "body": "ghs_superSecret\u0000Token12345"}]}`,
		}
		for name, raw := range cases {
			t.Run(name, func(t *testing.T) {
				for _, known := range []string{secret, ""} {
					got, err := ReadFile(writeReviewFile(t, []byte(raw)), known)
					if !errors.Is(err, ErrContainsSecret) || got != nil {
						t.Fatalf("ReadFile() with secret %q = %+v, %v, want nil, ErrContainsSecret", known, got, err)
					}
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("error repeated the secret: %v", err)
					}
				}
			})
		}
	})

	t.Run("too many findings", func(t *testing.T) {
		list := make([]Finding, MaxFindings+1)
		for i := range list {
			list[i] = Finding{Title: "Title", Body: "Body"}
		}
		raw, err := json.Marshal(Review{Findings: list})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(writeReviewFile(t, raw), ""); err == nil {
			t.Fatalf("ReadFile() accepted %d findings", len(list))
		}
	})

	invalidCases := map[string]string{
		"malformed json":   `{"findings": [`,
		"empty file":       ``,
		"missing findings": `{}`,
		"null findings":    `{"findings": null}`,
		"unknown field":    `{"findings": [], "conclusion": "success"}`,
		"unknown entry":    `{"findings": [{"title": "t", "body": "b", "severity": "high"}]}`,
		"trailing data":    `{"findings": []} {}`,
		"oversized summary": fmt.Sprintf(`{"summary": %q, "findings": []}`,
			strings.Repeat("s", MaxSummarySize+1)),
		"empty title":     `{"findings": [{"title": "   ", "body": "b"}]}`,
		"multiline title": `{"findings": [{"title": "line1\nline2", "body": "b"}]}`,
		"oversized title": fmt.Sprintf(`{"findings": [{"title": %q, "body": "b"}]}`,
			strings.Repeat("t", untrusted.MaxTitleSize+1)),
		"empty body": `{"findings": [{"title": "t", "body": "  \n "}]}`,
		"oversized body": fmt.Sprintf(`{"findings": [{"title": "t", "body": %q}]}`,
			strings.Repeat("b", untrusted.MaxBodySize+1)),
		"multiline path": `{"findings": [{"title": "t", "body": "b", "path": "a\nb"}]}`,
		"oversized path": fmt.Sprintf(`{"findings": [{"title": "t", "body": "b", "path": %q}]}`,
			strings.Repeat("p", untrusted.MaxPathSize+1)),
		"negative line":     `{"findings": [{"title": "t", "body": "b", "path": "a.go", "line": -1}]}`,
		"line without path": `{"findings": [{"title": "t", "body": "b", "line": 10}]}`,
	}
	for name, content := range invalidCases {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadFile(writeReviewFile(t, []byte(content)), ""); err == nil {
				t.Fatalf("ReadFile() succeeded: %+v, want error", got)
			}
		})
	}
}

func TestReadFileErrors(t *testing.T) {
	entry := func(title, body, path string) string {
		return fmt.Sprintf(`{"findings": [{"title": "t", "body": "b"}, {"title": %q, "body": %q, "path": %q}]}`, title, body, path)
	}
	for _, tt := range []struct {
		name    string
		content string
		want    string
	}{
		{"malformed json", `{"findings": [`, "review file is not valid JSON"},
		{"wrong type", `{"findings": "agent text"}`, "review file is not valid JSON"},
		{"unknown field", `{"findings": [], "extra": 1}`, "review file contains an unknown JSON field"},
		{"trailing data", `{"findings": []} {}`, "review file has trailing data after the JSON object"},
		{"empty title", entry(" ", "b", ""), "finding 2 has an empty title"},
		{"multi-line title", entry("a\nb", "b", ""), "finding 2 has a multi-line title"},
		{"long title", entry(strings.Repeat("t", 257), "b", ""), "finding 2 title is longer than 256 bytes"},
		{"empty body", entry("t", " ", ""), "finding 2 has an empty body"},
		{"long body", entry("t", strings.Repeat("b", 32769), ""), "finding 2 body is longer than 32768 bytes"},
		{"multi-line path", entry("t", "b", "a\nb"), "finding 2 has a multi-line path"},
		{"long path", entry("t", "b", "./"+strings.Repeat("p", 513)), "finding 2 path is longer than 512 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ReadFile(writeReviewFile(t, []byte(tt.content)), ""); err == nil || err.Error() != tt.want {
				t.Fatalf("ReadFile() err = %v, want %s", err, tt.want)
			}
		})
	}

	t.Run("path fits without ./", func(t *testing.T) {
		if _, err := ReadFile(writeReviewFile(t, []byte(entry("t", "b", "./"+strings.Repeat("p", 512)))), ""); err != nil {
			t.Fatalf("ReadFile() err = %v, want nil", err)
		}
	})
}

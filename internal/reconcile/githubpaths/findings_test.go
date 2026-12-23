package githubpaths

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

func TestReadFindings(t *testing.T) {
	write := func(t *testing.T, content []byte) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FindingsFileName), content, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	t.Run("missing file", func(t *testing.T) {
		got, err := ReadFindings(t.TempDir())
		if err != nil || got != nil {
			t.Fatalf("ReadFindings() = %+v, %v, want nil, nil", got, err)
		}
	})

	t.Run("empty findings list", func(t *testing.T) {
		got, err := ReadFindings(write(t, []byte(`{"findings": []}`)))
		if err != nil || len(got) != 0 {
			t.Fatalf("ReadFindings() = %+v, %v, want empty slice", got, err)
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
		got, err := ReadFindings(write(t, []byte(raw)))
		if err != nil {
			t.Fatalf("ReadFindings() err = %v", err)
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
			t.Fatalf("ReadFindings() =\n%+v\nwant\n%+v", got, want)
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
		got, err := ReadFindings(write(t, []byte(raw)))
		if err != nil {
			t.Fatalf("ReadFindings() err = %v", err)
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
			t.Fatalf("ReadFindings() =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(secret, []byte(`{"findings": []}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, FindingsFileName)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadFindings(dir); err == nil {
			t.Fatalf("ReadFindings() followed a symlink: %+v", got)
		}
	})

	t.Run("fifo", func(t *testing.T) {
		dir := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(dir, FindingsFileName), 0o600); err != nil {
			t.Skip(err)
		}
		if _, err := ReadFindings(dir); err == nil {
			t.Fatal("ReadFindings() read a fifo")
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FindingsFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFindings(dir); err == nil {
			t.Fatal("ReadFindings() read a directory")
		}
	})

	t.Run("oversized", func(t *testing.T) {
		buf := make([]byte, MaxFindingsSize+1)
		for i := range buf {
			buf[i] = ' '
		}
		if _, err := ReadFindings(write(t, buf)); !errors.Is(err, ErrFindingsTooLarge) {
			t.Fatalf("ReadFindings() err = %v, want ErrFindingsTooLarge", err)
		}
	})

	t.Run("invalid utf-8", func(t *testing.T) {
		if _, err := ReadFindings(write(t, []byte{0xff, 0xfe})); err == nil {
			t.Fatal("ReadFindings() accepted invalid UTF-8")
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
		if _, err := ReadFindings(write(t, raw)); err == nil {
			t.Fatalf("ReadFindings() accepted %d findings, want error", len(list))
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
			if got, err := ReadFindings(write(t, []byte(content))); err == nil {
				t.Fatalf("ReadFindings() = %+v, want error", got)
			}
		})
	}
}

func TestReadFindingsErrors(t *testing.T) {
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
			if err := os.WriteFile(filepath.Join(dir, FindingsFileName), []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadFindings(dir); err == nil || err.Error() != tt.want {
				t.Fatalf("ReadFindings() err = %v, want %s", err, tt.want)
			}
		})
	}
}

func TestEncodeDecodeFinding(t *testing.T) {
	cases := []struct {
		name    string
		finding Finding
		prefix  string
		suffix  string
	}{
		{
			name: "basic",
			finding: Finding{
				ID:    "question-readuntrusted-dup",
				Title: "Deduplicate readUntrusted",
				Body:  "Details here.",
				Path:  "internal/question",
			},
			prefix: "Details here.\n\n",
			suffix: "\n",
		},
		{
			name: "without path",
			finding: Finding{
				ID:    "repo-wide",
				Title: "Check workflows",
				Body:  "Something to check.",
			},
			prefix: "Something to check.\n\n",
		},
		{
			name: "body with comment closer and dashes",
			finding: Finding{
				ID:    "html-comment-break",
				Title: "Handle --> and -- in markdown",
				Body:  "Watch out for --> closing comments, --- rules, <!-- opens, and a > b.",
				Path:  "internal/findings",
			},
			prefix: "Watch out for --> closing comments.\n\n",
			suffix: "\nFooter text.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comment, err := EncodeFinding(tc.finding)
			if err != nil {
				t.Fatalf("EncodeFinding() err = %v", err)
			}
			if !strings.HasPrefix(comment, commentPrefix) || !strings.HasSuffix(comment, commentSuffix) {
				t.Fatalf("EncodeFinding() = %q, missing comment wrapper", comment)
			}
			inner := strings.TrimSuffix(strings.TrimPrefix(comment, commentPrefix), commentSuffix)
			if strings.Contains(inner, "--") {
				t.Errorf("encoded payload contains \"--\": %s", inner)
			}
			if strings.Contains(inner, ">") {
				t.Errorf("encoded payload contains \">\": %s", inner)
			}

			issueBody := tc.prefix + comment + tc.suffix
			got, ok, err := DecodeFinding(issueBody)
			if err != nil {
				t.Fatalf("DecodeFinding() err = %v", err)
			}
			if !ok {
				t.Fatal("DecodeFinding() ok = false, want true")
			}
			if got != tc.finding {
				t.Fatalf("DecodeFinding() =\n%+v\nwant\n%+v", got, tc.finding)
			}
		})
	}

	t.Run("no comment", func(t *testing.T) {
		got, ok, err := DecodeFinding("Just a regular issue body.")
		if err != nil || ok || got != (Finding{}) {
			t.Fatalf("DecodeFinding() = %+v, %v, %v, want zero, false, nil", got, ok, err)
		}
	})

	t.Run("unterminated comment", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a"}`); err == nil {
			t.Fatal("DecodeFinding() accepted unterminated comment")
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{bad}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted invalid JSON")
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a","extra":1}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted unknown field")
		}
	})

	t.Run("trailing data", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a"} {}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted trailing data")
		}
	})
}

func TestWritePriorFindings(t *testing.T) {
	t.Run("nil writes empty array", func(t *testing.T) {
		dir := t.TempDir()
		if err := WritePriorFindings(dir, nil); err != nil {
			t.Fatalf("WritePriorFindings() err = %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, PriorFindingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Findings []Finding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal prior.json: %v", err)
		}
		if doc.Findings == nil || len(doc.Findings) != 0 {
			t.Fatalf("doc.Findings = %#v, want empty non-nil slice", doc.Findings)
		}
	})

	t.Run("round trip findings", func(t *testing.T) {
		dir := t.TempDir()
		want := []Finding{
			{ID: "f-1", Title: "First", Body: "Details", Path: "internal/a"},
		}
		if err := WritePriorFindings(dir, want); err != nil {
			t.Fatalf("WritePriorFindings() err = %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, PriorFindingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Findings []Finding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal prior.json: %v", err)
		}
		if !slices.Equal(doc.Findings, want) {
			t.Fatalf("doc.Findings = %+v, want %+v", doc.Findings, want)
		}
	})
}

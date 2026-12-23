package githubreviews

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
	"unicode/utf8"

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
		raw, err := json.Marshal(Result{Findings: list})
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

func TestBuildCheck_TableRows(t *testing.T) {
	changed := ChangedLines{
		"pkg/auth.go": {42: {}, 55: {}},
		"pkg/util.go": {10: {}},
	}

	t.Run("blocking finding produces failure with blocking first", func(t *testing.T) {
		res := &Result{
			Summary: "One blocking bug and one style note.",
			Findings: []Finding{
				{
					Title:    "Style nit",
					Body:     "Rename variable x to userID.",
					Path:     "pkg/util.go",
					Line:     10,
					Blocking: false,
				},
				{
					Title:    "Missing auth check",
					Body:     "Validate the bearer token before calling deleteUser(id).",
					Path:     "pkg/auth.go",
					Line:     42,
					Blocking: true,
				},
			},
		}

		chk := BuildCheck(res, nil, changed)
		if chk.Conclusion != ConclusionFailure {
			t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionFailure)
		}
		if chk.Output.Summary != "One blocking bug and one style note." {
			t.Fatalf("Summary = %q", chk.Output.Summary)
		}

		blockingIdx := strings.Index(chk.Output.Text, "Missing auth check (`pkg/auth.go:42`)")
		otherIdx := strings.Index(chk.Output.Text, "Style nit (`pkg/util.go:10`)")
		if blockingIdx < 0 || otherIdx < 0 {
			t.Fatalf("Text missing expected findings:\n%s", chk.Output.Text)
		}
		if blockingIdx > otherIdx {
			t.Fatalf("blocking finding appeared after non-blocking finding:\n%s", chk.Output.Text)
		}
		if !strings.Contains(chk.Output.Text, "Validate the bearer token before calling deleteUser(id).") {
			t.Fatalf("Text missing blocking finding body:\n%s", chk.Output.Text)
		}

		if len(chk.Output.Annotations) != 2 {
			t.Fatalf("len(Annotations) = %d, want 2", len(chk.Output.Annotations))
		}
		if chk.Output.Annotations[0].Path != "pkg/auth.go" ||
			chk.Output.Annotations[0].StartLine != 42 ||
			chk.Output.Annotations[0].EndLine != 42 ||
			chk.Output.Annotations[0].AnnotationLevel != AnnotationLevelFailure {
			t.Fatalf("Annotations[0] = %+v", chk.Output.Annotations[0])
		}
		if chk.Output.Annotations[1].Path != "pkg/util.go" ||
			chk.Output.Annotations[1].StartLine != 10 ||
			chk.Output.Annotations[1].AnnotationLevel != AnnotationLevelNotice {
			t.Fatalf("Annotations[1] = %+v", chk.Output.Annotations[1])
		}
	})

	t.Run("only non-blocking findings produces success", func(t *testing.T) {
		res := &Result{
			Findings: []Finding{
				{
					Title: "Optional cleanup",
					Body:  "Could simplify this loop.",
					Path:  "pkg/util.go",
					Line:  10,
				},
			},
		}
		chk := BuildCheck(res, nil, changed)
		if chk.Conclusion != ConclusionSuccess {
			t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionSuccess)
		}
		if !strings.Contains(chk.Output.Text, "Optional cleanup (`pkg/util.go:10`)") {
			t.Fatalf("Text = %q", chk.Output.Text)
		}
		if len(chk.Output.Annotations) != 1 || chk.Output.Annotations[0].AnnotationLevel != AnnotationLevelNotice {
			t.Fatalf("Annotations = %+v", chk.Output.Annotations)
		}
	})

	t.Run("no findings produces success", func(t *testing.T) {
		res := &Result{Findings: []Finding{}}
		chk := BuildCheck(res, nil, changed)
		if chk.Conclusion != ConclusionSuccess {
			t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionSuccess)
		}
		if chk.Output.Text != "" {
			t.Fatalf("Text = %q, want empty", chk.Output.Text)
		}
		if len(chk.Output.Annotations) != 0 {
			t.Fatalf("Annotations = %+v, want empty", chk.Output.Annotations)
		}
	})

	t.Run("missing file produces neutral with reason", func(t *testing.T) {
		chk := BuildCheck(nil, nil, changed)
		if chk.Conclusion != ConclusionNeutral {
			t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionNeutral)
		}
		if chk.Output.Summary == "" {
			t.Fatal("Summary is empty, want reason")
		}
		if chk.Output.Text != "" || len(chk.Output.Annotations) != 0 {
			t.Fatalf("unexpected text/annotations: %+v", chk.Output)
		}
	})

	t.Run("invalid file produces neutral with reason and no leaked content", func(t *testing.T) {
		const secret = "ghs_doNotRepeatThisSecret"
		raw := fmt.Sprintf(`{"summary": "secret summary %s", "findings": [{"title": "leak", "body": "secret body %s"}]}`, secret, secret)
		res, err := ReadFile(writeReviewFile(t, []byte(raw)), secret)
		if !errors.Is(err, ErrContainsSecret) {
			t.Fatalf("ReadFile() err = %v, want ErrContainsSecret", err)
		}
		chk := BuildCheck(res, err, changed)
		if chk.Conclusion != ConclusionNeutral {
			t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionNeutral)
		}
		combined := chk.Output.Title + "\n" + chk.Output.Summary + "\n" + chk.Output.Text
		for _, forbidden := range []string{secret, "secret summary", "secret body"} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("neutral check repeated %q:\n%s", forbidden, combined)
			}
		}
		if len(chk.Output.Annotations) != 0 {
			t.Fatalf("Annotations = %+v, want empty", chk.Output.Annotations)
		}
	})
}

func TestBuildCheck_OutsideDiff(t *testing.T) {
	changed := ChangedLines{
		"pkg/changed.go": {20: {}},
	}
	res := &Result{
		Findings: []Finding{
			{
				Title:    "Changed line bug",
				Body:     "Fix line 20.",
				Path:     "pkg/changed.go",
				Line:     20,
				Blocking: true,
			},
			{
				Title:    "Unchanged line bug",
				Body:     "Fix line 99 in same file.",
				Path:     "pkg/changed.go",
				Line:     99,
				Blocking: true,
			},
			{
				Title:    "Unchanged file bug",
				Body:     "Fix untouched file.",
				Path:     "pkg/other.go",
				Line:     5,
				Blocking: true,
			},
			{
				Title:    "File-level note",
				Body:     "No line number.",
				Path:     "pkg/changed.go",
				Blocking: false,
			},
			{
				Title:    "Repo-wide note",
				Body:     "No path or line.",
				Blocking: false,
			},
		},
	}

	chk := BuildCheck(res, nil, changed)
	if chk.Conclusion != ConclusionFailure {
		t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionFailure)
	}
	if len(chk.Output.Annotations) != 1 {
		t.Fatalf("len(Annotations) = %d, want 1: %+v", len(chk.Output.Annotations), chk.Output.Annotations)
	}
	if chk.Output.Annotations[0].Title != "Changed line bug" {
		t.Fatalf("Annotations[0] = %+v", chk.Output.Annotations[0])
	}

	// All 5 findings must still appear in Output.Text.
	for _, want := range []string{
		"Changed line bug (`pkg/changed.go:20`)",
		"Unchanged line bug (`pkg/changed.go:99`)",
		"Unchanged file bug (`pkg/other.go:5`)",
		"File-level note (`pkg/changed.go`)",
		"Repo-wide note\n",
	} {
		if !strings.Contains(chk.Output.Text, want) {
			t.Fatalf("Text missing %q:\n%s", want, chk.Output.Text)
		}
	}
}

func TestBuildCheck_MoreThan50Findings(t *testing.T) {
	changed := ChangedLines{"pkg/big.go": make(map[int]struct{})}
	var findings []Finding

	for i := 1; i <= 35; i++ {
		changed["pkg/big.go"][i] = struct{}{}
		findings = append(findings, Finding{
			Title:    fmt.Sprintf("Other %d", i),
			Body:     fmt.Sprintf("Non-blocking detail %d.", i),
			Path:     "pkg/big.go",
			Line:     i,
			Blocking: false,
		})
	}
	for i := 1; i <= 30; i++ {
		line := 100 + i
		changed["pkg/big.go"][line] = struct{}{}
		findings = append(findings, Finding{
			Title:    fmt.Sprintf("Blocking %d", i),
			Body:     fmt.Sprintf("Blocking detail %d.", i),
			Path:     "pkg/big.go",
			Line:     line,
			Blocking: true,
		})
	}

	chk := BuildCheck(&Result{Findings: findings}, nil, changed)
	if chk.Conclusion != ConclusionFailure {
		t.Fatalf("Conclusion = %q, want %q", chk.Conclusion, ConclusionFailure)
	}
	if len(chk.Output.Annotations) != MaxAnnotations {
		t.Fatalf("len(Annotations) = %d, want %d", len(chk.Output.Annotations), MaxAnnotations)
	}

	// First 30 annotations must be all 30 blocking findings.
	for i := 0; i < 30; i++ {
		a := chk.Output.Annotations[i]
		if a.AnnotationLevel != AnnotationLevelFailure || a.StartLine != 101+i {
			t.Fatalf("Annotations[%d] = %+v, want blocking at line %d", i, a, 101+i)
		}
	}
	// Remaining 20 annotations must be the first 20 non-blocking findings.
	for i := 0; i < 20; i++ {
		a := chk.Output.Annotations[30+i]
		if a.AnnotationLevel != AnnotationLevelNotice || a.StartLine != 1+i {
			t.Fatalf("Annotations[%d] = %+v, want notice at line %d", 30+i, a, 1+i)
		}
	}

	// Text must still list all 65 findings, with blocking findings first.
	firstBlocking := strings.Index(chk.Output.Text, "Blocking 1 (`pkg/big.go:101`)")
	lastBlocking := strings.Index(chk.Output.Text, "Blocking 30 (`pkg/big.go:130`)")
	firstOther := strings.Index(chk.Output.Text, "Other 1 (`pkg/big.go:1`)")
	lastOther := strings.Index(chk.Output.Text, "Other 35 (`pkg/big.go:35`)")
	if firstBlocking < 0 || lastBlocking < 0 || firstOther < 0 || lastOther < 0 {
		t.Fatalf("Text missing expected findings")
	}
	if !(firstBlocking < lastBlocking && lastBlocking < firstOther && firstOther < lastOther) {
		t.Fatalf("unexpected order in Text: %d, %d, %d, %d", firstBlocking, lastBlocking, firstOther, lastOther)
	}
}

func TestBuildCheck_TruncatesLongText(t *testing.T) {
	body := strings.Repeat("é", 20000)
	res := &Result{
		Findings: []Finding{
			{Title: "First", Body: body, Path: "a.go", Line: 1, Blocking: true},
			{Title: "Second", Body: body, Path: "a.go", Line: 2, Blocking: true},
			{Title: "Third", Body: body, Path: "a.go", Line: 3, Blocking: true},
			{Title: "Fourth", Body: body, Path: "a.go", Line: 4, Blocking: true},
		},
	}
	chk := BuildCheck(res, nil, nil)
	if !utf8.ValidString(chk.Output.Text) {
		t.Fatal("truncated Text is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(chk.Output.Text); n > MaxCheckTextChars {
		t.Fatalf("Text rune count = %d, want <= %d", n, MaxCheckTextChars)
	}
	if !strings.HasSuffix(chk.Output.Text, truncationSuffix) {
		t.Fatalf("Text does not end with truncation suffix")
	}
}

func TestParsePatch(t *testing.T) {
	patch := strings.Join([]string{
		"@@ -10,4 +10,6 @@ func example() {",
		" context10",
		"-deleted11",
		"+added11",
		"+added12",
		" context13",
		"+added14",
		"@@ -30 +32,2 @@ func second() {",
		"-old30",
		"+new32",
		"+new33",
		`\ No newline at end of file`,
	}, "\n")

	got := ParsePatch(patch)
	want := map[int]struct{}{
		11: {},
		12: {},
		14: {},
		32: {},
		33: {},
	}
	if len(got) != len(want) {
		t.Fatalf("ParsePatch() = %v, want %v", got, want)
	}
	for line := range want {
		if _, ok := got[line]; !ok {
			t.Fatalf("ParsePatch() missing line %d: %v", line, got)
		}
	}
}

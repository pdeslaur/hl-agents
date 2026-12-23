package githubreviews

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
)

func TestBuildCheck_TableRows(t *testing.T) {
	changed := ChangedLines{
		"pkg/auth.go": {42: {}, 55: {}},
		"pkg/util.go": {10: {}},
	}

	t.Run("blocking finding produces failure with blocking first", func(t *testing.T) {
		res := &reportreview.Review{
			Summary: "One blocking bug and one style note.",
			Findings: []reportreview.Finding{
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
		res := &reportreview.Review{
			Findings: []reportreview.Finding{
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
		res := &reportreview.Review{Findings: []reportreview.Finding{}}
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

	t.Run("missing review produces neutral with reason", func(t *testing.T) {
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
		dir := t.TempDir()
		writeReview(t, dir, raw)
		res, err := reportreview.ReadFile(dir, secret)
		if !errors.Is(err, reportreview.ErrContainsSecret) {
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
	res := &reportreview.Review{
		Findings: []reportreview.Finding{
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
	var findings []reportreview.Finding

	for i := 1; i <= 35; i++ {
		changed["pkg/big.go"][i] = struct{}{}
		findings = append(findings, reportreview.Finding{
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
		findings = append(findings, reportreview.Finding{
			Title:    fmt.Sprintf("Blocking %d", i),
			Body:     fmt.Sprintf("Blocking detail %d.", i),
			Path:     "pkg/big.go",
			Line:     line,
			Blocking: true,
		})
	}

	chk := BuildCheck(&reportreview.Review{Findings: findings}, nil, changed)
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
	res := &reportreview.Review{
		Findings: []reportreview.Finding{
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

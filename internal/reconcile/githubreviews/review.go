// Package githubreviews finds the pull request commits that need a review, and publishes the review as a GitHub check
// run.
//
// A review agent reports its review with the tool in the reportreview package. The microVM is untrusted, so what the
// tool wrote is checked and sanitized again, and the host always decides the check's name and conclusion.
package githubreviews

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
)

// GitHub Check Runs API limits. Lengths are in runes.
const (
	// MaxAnnotations is the maximum number of annotations accepted per request.
	MaxAnnotations            = 50
	MaxCheckSummaryChars      = 65535
	MaxCheckTextChars         = 65535
	MaxAnnotationTitleChars   = 255
	MaxAnnotationMessageChars = 65535
)

// Check run statuses and conclusions used by reviews.
const (
	StatusQueued     = "queued"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"

	ConclusionSuccess = "success"
	ConclusionFailure = "failure"
	ConclusionNeutral = "neutral"
	ConclusionSkipped = "skipped"

	AnnotationLevelNotice  = "notice"
	AnnotationLevelWarning = "warning"
	AnnotationLevelFailure = "failure"
)

const truncationSuffix = "\n\n...(truncated)"

// Check is the completed check run conclusion and output produced from a review.
type Check struct {
	Conclusion string             `json:"conclusion"`
	Output     github.CheckOutput `json:"output"`
}

// ChangedLines maps a file path to the 1-based lines that a pull request adds or modifies on its head side.
type ChangedLines map[string]map[int]struct{}

// Contains reports whether (path, line) is a changed line in c.
func (c ChangedLines) Contains(path string, line int) bool {
	if path == "" || line <= 0 {
		return false
	}
	lines, ok := c[path]
	if !ok {
		return false
	}
	_, ok = lines[line]
	return ok
}

// BuildCheck turns the outcome of reportreview.ReadFile into a check: Failure with a blocking finding, Success without one,
// and Neutral with the reason when there is no valid review. Blocking findings come first. Annotations are
// capped at MaxAnnotations and exclude findings outside changed, while Output.Text lists all findings.
func BuildCheck(result *reportreview.Review, readErr error, changed ChangedLines) Check {
	if readErr != nil {
		return Check{
			Conclusion: ConclusionNeutral,
			Output: github.CheckOutput{
				Title:   "Review findings were rejected",
				Summary: truncateRunes(fmt.Sprintf("Could not publish review findings: %s.", readErr.Error()), MaxCheckSummaryChars, truncationSuffix),
			},
		}
	}
	if result == nil {
		return Check{
			Conclusion: ConclusionNeutral,
			Output: github.CheckOutput{
				Title:   "Review did not produce findings",
				Summary: "The review agent did not report a review.",
			},
		}
	}

	var blocking, other []reportreview.Finding
	for _, f := range result.Findings {
		if f.Blocking {
			blocking = append(blocking, f)
		} else {
			other = append(other, f)
		}
	}

	conclusion := ConclusionSuccess
	var title string
	if len(blocking) > 0 {
		conclusion = ConclusionFailure
		if len(other) > 0 {
			title = fmt.Sprintf("Review failed: %s, %s",
				pluralize(len(blocking), "blocking finding", "blocking findings"),
				pluralize(len(other), "other finding", "other findings"))
		} else {
			title = fmt.Sprintf("Review failed: %s",
				pluralize(len(blocking), "blocking finding", "blocking findings"))
		}
	} else if len(other) > 0 {
		title = fmt.Sprintf("Review passed: %s",
			pluralize(len(other), "other finding", "other findings"))
	} else {
		title = "Review passed: no findings"
	}

	summary := result.Summary
	if summary == "" {
		switch {
		case len(blocking) > 0 && len(other) > 0:
			summary = fmt.Sprintf("Found %s and %s.",
				pluralize(len(blocking), "blocking finding", "blocking findings"),
				pluralize(len(other), "other finding", "other findings"))
		case len(blocking) > 0:
			summary = fmt.Sprintf("Found %s.",
				pluralize(len(blocking), "blocking finding", "blocking findings"))
		case len(other) > 0:
			summary = fmt.Sprintf("No blocking findings. Found %s.",
				pluralize(len(other), "other finding", "other findings"))
		default:
			summary = "No findings."
		}
	}

	text := formatFindingsText(blocking, other)
	annotations := buildAnnotations(blocking, other, changed)

	return Check{
		Conclusion: conclusion,
		Output: github.CheckOutput{
			Title:       title,
			Summary:     truncateRunes(summary, MaxCheckSummaryChars, truncationSuffix),
			Text:        truncateRunes(text, MaxCheckTextChars, truncationSuffix),
			Annotations: annotations,
		},
	}
}

func formatFindingsText(blocking, other []reportreview.Finding) string {
	if len(blocking) == 0 && len(other) == 0 {
		return ""
	}
	var b strings.Builder
	writeSection := func(heading string, list []reportreview.Finding) {
		if len(list) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("## ")
		b.WriteString(heading)
		for i, f := range list {
			b.WriteString("\n\n### ")
			b.WriteString(strconv.Itoa(i + 1))
			b.WriteString(". ")
			b.WriteString(f.Title)
			if loc := formatLocation(f.Path, f.Line); loc != "" {
				b.WriteString(" (`")
				b.WriteString(loc)
				b.WriteString("`)")
			}
			b.WriteString("\n\n")
			b.WriteString(f.Body)
		}
	}
	writeSection("Blocking findings", blocking)
	writeSection("Other findings", other)
	return b.String()
}

func formatLocation(path string, line int) string {
	switch {
	case path != "" && line > 0:
		return fmt.Sprintf("%s:%d", path, line)
	case path != "":
		return path
	default:
		return ""
	}
}

func buildAnnotations(blocking, other []reportreview.Finding, changed ChangedLines) []github.CheckAnnotation {
	if len(changed) == 0 {
		return nil
	}
	var out []github.CheckAnnotation
	appendFrom := func(list []reportreview.Finding, level string) {
		for _, f := range list {
			if len(out) >= MaxAnnotations {
				return
			}
			if !changed.Contains(f.Path, f.Line) {
				continue
			}
			out = append(out, github.CheckAnnotation{
				Path:            f.Path,
				StartLine:       f.Line,
				EndLine:         f.Line,
				AnnotationLevel: level,
				Title:           truncateRunes(f.Title, MaxAnnotationTitleChars, "..."),
				Message:         truncateRunes(f.Body, MaxAnnotationMessageChars, truncationSuffix),
			})
		}
	}
	appendFrom(blocking, AnnotationLevelFailure)
	appendFrom(other, AnnotationLevelNotice)
	return out
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func truncateRunes(s string, maxChars int, suffix string) string {
	if maxChars <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	suffixRunes := utf8.RuneCountInString(suffix)
	if suffixRunes >= maxChars {
		return takeRunes(s, maxChars)
	}
	return takeRunes(s, maxChars-suffixRunes) + suffix
}

func takeRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// ParsePatch returns the 1-based head-side lines that a single file's unified diff adds or modifies.
func ParsePatch(patch string) map[int]struct{} {
	if patch == "" {
		return nil
	}
	var changed map[int]struct{}
	newLine := 0
	inHunk := false

	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			start, ok := parseHunkNewStart(line)
			if !ok {
				inHunk = false
				continue
			}
			newLine = start
			inHunk = true
			continue
		}
		if !inHunk {
			continue
		}
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			if changed == nil {
				changed = make(map[int]struct{})
			}
			changed[newLine] = struct{}{}
			newLine++
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			// Deleted line; does not advance the head-side line counter.
		case strings.HasPrefix(line, "\\"):
			// "\ No newline at end of file" marker.
		case strings.HasPrefix(line, " "):
			newLine++
		}
	}
	return changed
}

// parseHunkNewStart returns 12 for a hunk header such as "@@ -10,6 +12,8 @@ func foo()".
func parseHunkNewStart(header string) (int, bool) {
	rest := strings.TrimPrefix(header, "@@ ")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return 0, false
	}
	for _, field := range strings.Fields(rest[:end]) {
		if !strings.HasPrefix(field, "+") {
			continue
		}
		numPart := field[1:]
		if comma := strings.IndexByte(numPart, ','); comma >= 0 {
			numPart = numPart[:comma]
		}
		n, err := strconv.Atoi(numPart)
		if err != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

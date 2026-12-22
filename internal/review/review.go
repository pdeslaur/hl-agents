// Package review defines the schema for pull request review findings written
// by a microVM, reads and validates them on the host, and publishes them as a
// GitHub check run.
//
// Because the microVM is untrusted, the host always decides the check's name
// and conclusion, refuses symlinks, special files, oversized files, invalid
// UTF-8, and any file containing the run's GitHub token, and sanitizes all
// text before publishing it.
package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// GuestDir is where a run's review folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/review"

// FileName is the file the review agent writes its findings to, in GuestDir.
const FileName = "findings.json"

// GuestFile is the full path of the review findings file in the microVM. Runs
// get it as $HL_AGENTS_REVIEW_FILE.
const GuestFile = GuestDir + "/" + FileName

// EnvVar is the variable that tells the agent where to write its findings.
const EnvVar = "HL_AGENTS_REVIEW_FILE"

// Limits on the untrusted review file and its entries.
const (
	// MaxSize is the largest review file that's accepted, in bytes.
	MaxSize = 256 << 10
	// MaxFindings is the maximum number of findings allowed in one file.
	MaxFindings = 200
	// MaxSummarySize is the longest review summary, in bytes.
	MaxSummarySize = 2048
	// MaxTitleSize is the longest finding title, in bytes.
	MaxTitleSize = 256
	// MaxBodySize is the longest finding body, in bytes.
	MaxBodySize = 32 << 10
	// MaxPathSize is the longest finding path, in bytes.
	MaxPathSize = 512
)

// GitHub Check Runs API limits.
const (
	// MaxAnnotations is the maximum number of annotations accepted per request.
	MaxAnnotations = 50
	// MaxCheckSummaryChars is the maximum length of a check summary, in runes.
	MaxCheckSummaryChars = 65535
	// MaxCheckTextChars is the maximum length of a check text body, in runes.
	MaxCheckTextChars = 65535
	// MaxAnnotationTitleChars is the maximum length of an annotation title, in runes.
	MaxAnnotationTitleChars = 255
	// MaxAnnotationMessageChars is the maximum length of an annotation message, in runes.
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

	AnnotationLevelNotice  = "notice"
	AnnotationLevelWarning = "warning"
	AnnotationLevelFailure = "failure"
)

var (
	// ErrTooLarge is returned for a review file over MaxSize.
	ErrTooLarge = fmt.Errorf("review file is larger than %d bytes", MaxSize)
	// ErrContainsSecret is returned when the review file contains the run's GitHub token.
	ErrContainsSecret = errors.New("review file contains the run's GitHub token")
)

const truncationSuffix = "\n\n...(truncated)"

// Result is the review written by an agent.
type Result struct {
	Summary  string    `json:"summary,omitempty"`
	Findings []Finding `json:"findings"`
}

// Finding is one issue reported by a review agent on a pull request.
type Finding struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
}

// Annotation is one inline check annotation shown on a pull request diff.
type Annotation struct {
	Path            string `json:"path"`
	StartLine       int    `json:"start_line"`
	EndLine         int    `json:"end_line"`
	AnnotationLevel string `json:"annotation_level"`
	Message         string `json:"message"`
	Title           string `json:"title,omitempty"`
}

// CheckOutput is the output section of a GitHub check run.
type CheckOutput struct {
	Title       string       `json:"title"`
	Summary     string       `json:"summary"`
	Text        string       `json:"text,omitempty"`
	Annotations []Annotation `json:"annotations,omitempty"`
}

// Check is the completed check run conclusion and output produced from a review.
type Check struct {
	Conclusion string
	Output     CheckOutput
}

// ChangedLines maps a repository-relative file path to the set of 1-based line
// numbers added or modified on the head side of a pull request diff.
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

// ReadFile reads and validates FileName in dir, returning (nil, nil) when the
// file does not exist. It refuses symlinks, non-regular files, files over
// MaxSize, invalid UTF-8, files containing secret (when non-empty), unknown
// JSON fields, too many findings, and invalid or oversized fields. Returned
// error messages never repeat untrusted file content.
func ReadFile(dir, secret string) (*Result, error) {
	raw, err := untrusted.ReadFile(filepath.Join(dir, FileName), MaxSize)
	if err != nil {
		return nil, classifyReadError(err)
	}
	if raw == nil {
		return nil, nil
	}
	if secret != "" && bytes.Contains(raw, []byte(secret)) {
		return nil, ErrContainsSecret
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc Result
	if err := dec.Decode(&doc); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			return nil, errors.New("review file contains an unknown JSON field")
		}
		return nil, errors.New("review file is not valid JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("review file has trailing data after the JSON object")
	}

	// Check decoded fields as well in case the secret was JSON-escaped.
	if ContainsSecret(&doc, secret) {
		return nil, ErrContainsSecret
	}

	if doc.Findings == nil {
		return nil, errors.New("review file is missing the findings array")
	}
	if len(doc.Findings) > MaxFindings {
		return nil, fmt.Errorf("review file has %d findings, want at most %d", len(doc.Findings), MaxFindings)
	}

	summary := question.Sanitize(doc.Summary)
	if len(summary) > MaxSummarySize {
		return nil, fmt.Errorf("review summary is longer than %d bytes", MaxSummarySize)
	}

	out := make([]Finding, 0, len(doc.Findings))
	for i, f := range doc.Findings {
		title := question.Sanitize(f.Title)
		switch {
		case title == "":
			return nil, fmt.Errorf("finding %d has an empty title", i+1)
		case strings.Contains(title, "\n"):
			return nil, fmt.Errorf("finding %d has a multi-line title", i+1)
		case len(title) > MaxTitleSize:
			return nil, fmt.Errorf("finding %d title is longer than %d bytes", i+1, MaxTitleSize)
		}

		body := question.Sanitize(f.Body)
		switch {
		case body == "":
			return nil, fmt.Errorf("finding %d has an empty body", i+1)
		case len(body) > MaxBodySize:
			return nil, fmt.Errorf("finding %d body is longer than %d bytes", i+1, MaxBodySize)
		}

		path := question.Sanitize(f.Path)
		for strings.HasPrefix(path, "./") {
			path = strings.TrimPrefix(path, "./")
		}
		switch {
		case strings.Contains(path, "\n"):
			return nil, fmt.Errorf("finding %d has a multi-line path", i+1)
		case len(path) > MaxPathSize:
			return nil, fmt.Errorf("finding %d path is longer than %d bytes", i+1, MaxPathSize)
		}

		if f.Line < 0 {
			return nil, fmt.Errorf("finding %d has a negative line number", i+1)
		}
		if f.Line > 0 && path == "" {
			return nil, fmt.Errorf("finding %d sets a line number without a path", i+1)
		}

		out = append(out, Finding{
			Title:    title,
			Body:     body,
			Path:     path,
			Line:     f.Line,
			Blocking: f.Blocking,
		})
	}

	return &Result{
		Summary:  summary,
		Findings: out,
	}, nil
}

func classifyReadError(err error) error {
	switch {
	case errors.Is(err, untrusted.ErrTooLarge):
		return ErrTooLarge
	case errors.Is(err, untrusted.ErrNotRegular):
		return errors.New("review file is not a regular file")
	case errors.Is(err, untrusted.ErrInvalidUTF8):
		return errors.New("review file is not valid UTF-8")
	case errors.Is(err, syscall.ELOOP):
		return errors.New("review file is a symlink")
	default:
		return errors.New("review file could not be read")
	}
}

// ContainsSecret reports whether secret appears in any text field of r.
func ContainsSecret(r *Result, secret string) bool {
	if r == nil || secret == "" {
		return false
	}
	if strings.Contains(r.Summary, secret) {
		return true
	}
	for _, f := range r.Findings {
		if strings.Contains(f.Title, secret) || strings.Contains(f.Body, secret) || strings.Contains(f.Path, secret) {
			return true
		}
	}
	return false
}

// BuildCheck turns the outcome of ReadFile into a completed GitHub check.
//
//   - At least one blocking finding -> Failure
//   - Only non-blocking findings, or none -> Success
//   - Missing or invalid file -> Neutral, with the reason
//
// Blocking findings are listed first in both Output.Text and
// Output.Annotations. Annotations are capped at MaxAnnotations and exclude
// findings outside changed, while Output.Text lists all findings.
func BuildCheck(result *Result, readErr error, changed ChangedLines) Check {
	if readErr != nil {
		return Check{
			Conclusion: ConclusionNeutral,
			Output: CheckOutput{
				Title:   "Review findings were rejected",
				Summary: truncateRunes(fmt.Sprintf("Could not publish review findings: %s.", readErr.Error()), MaxCheckSummaryChars, truncationSuffix),
			},
		}
	}
	if result == nil {
		return Check{
			Conclusion: ConclusionNeutral,
			Output: CheckOutput{
				Title:   "Review did not produce findings",
				Summary: fmt.Sprintf("The review agent did not write %s.", FileName),
			},
		}
	}

	var blocking, other []Finding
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
		Output: CheckOutput{
			Title:       title,
			Summary:     truncateRunes(summary, MaxCheckSummaryChars, truncationSuffix),
			Text:        truncateRunes(text, MaxCheckTextChars, truncationSuffix),
			Annotations: annotations,
		},
	}
}

func formatFindingsText(blocking, other []Finding) string {
	if len(blocking) == 0 && len(other) == 0 {
		return ""
	}
	var b strings.Builder
	writeSection := func(heading string, list []Finding) {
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

func buildAnnotations(blocking, other []Finding, changed ChangedLines) []Annotation {
	if len(changed) == 0 {
		return nil
	}
	var out []Annotation
	appendFrom := func(list []Finding, level string) {
		for _, f := range list {
			if len(out) >= MaxAnnotations {
				return
			}
			if !changed.Contains(f.Path, f.Line) {
				continue
			}
			out = append(out, Annotation{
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

// ParsePatch parses a unified diff patch for a single file (such as the patch
// field returned by GitHub's pull request files API) and returns the set of
// 1-based line numbers added or modified on the head side.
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

// parseHunkNewStart extracts the starting head-side line number from a unified
// diff hunk header such as "@@ -10,6 +12,8 @@ func foo()".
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

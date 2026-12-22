// Package findings defines the schema for audit findings written by a microVM
// and safely reads and encodes them on the host.
//
// An audit agent writes its findings to a JSON file in a folder mounted from
// the host. Because the microVM is untrusted, this package opens the file
// without following symlinks, accepts only a regular file, caps its size and
// entry count, validates IDs, and neutralizes @mentions and HTML comments.
package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// GuestDir is where a run's findings folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/findings"

// FileName is the file the audit agent writes its findings to, in GuestDir.
const FileName = "findings.json"

// PriorFileName is the file listing open managed findings written by the host
// before boot, in GuestDir.
const PriorFileName = "prior.json"

// GuestFile is the full path of the findings file in the microVM. Runs get it
// as $HL_AGENTS_FINDINGS_FILE.
const GuestFile = GuestDir + "/" + FileName

// GuestPriorFile is the full path of the prior findings file in the microVM.
const GuestPriorFile = GuestDir + "/" + PriorFileName

// EnvVar is the variable that tells the agent where to write its findings.
const EnvVar = "HL_AGENTS_FINDINGS_FILE"

// Limits on the untrusted findings file and its entries.
const (
	// MaxSize is the largest findings file that's accepted, in bytes.
	MaxSize = 256 << 10
	// MaxFindings is the maximum number of findings allowed in one file.
	MaxFindings = 50
	// MaxTitleSize is the longest finding title, in bytes.
	MaxTitleSize = 256
	// MaxBodySize is the longest finding body, in bytes.
	MaxBodySize = 32 << 10
	// MaxPathSize is the longest finding path, in bytes.
	MaxPathSize = 512
)

// ErrTooLarge is returned for a findings file over MaxSize.
var ErrTooLarge = fmt.Errorf("findings file is larger than %d bytes", MaxSize)

// idRe matches a stable slug ID: lowercase ASCII letters, digits, and hyphens,
// starting with a letter or digit, 1 to 64 characters long.
var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Finding is one audit finding reported by an agent.
type Finding struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Path  string `json:"path,omitempty"`
}

// WritePrior writes prior findings to PriorFileName in dir using the same
// {"findings": [...]} envelope as FileName.
func WritePrior(dir string, prior []Finding) error {
	if prior == nil {
		prior = []Finding{}
	}
	doc := struct {
		Findings []Finding `json:"findings"`
	}{
		Findings: prior,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", PriorFileName, err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(dir, PriorFileName), raw, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", PriorFileName, err)
	}
	return nil
}

// ReadFile reads and validates FileName in dir, returning nil when the file
// does not exist. It refuses symlinks, non-regular files, files over MaxSize,
// invalid UTF-8, unknown JSON fields, too many findings, duplicate or invalid
// IDs, and oversized or empty titles/bodies. Titles, bodies, and paths are
// sanitized to neutralize @mentions, HTML comments, and control characters.
func ReadFile(dir string) ([]Finding, error) {
	raw, err := readUntrusted(filepath.Join(dir, FileName), MaxSize)
	if raw == nil || err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc struct {
		Findings []Finding `json:"findings"`
	}
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", FileName, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: data after the object", FileName)
	}
	if doc.Findings == nil {
		return nil, fmt.Errorf("parse %s: missing findings array", FileName)
	}
	if len(doc.Findings) > MaxFindings {
		return nil, fmt.Errorf("%s has %d findings, want at most %d", FileName, len(doc.Findings), MaxFindings)
	}

	seen := make(map[string]struct{}, len(doc.Findings))
	out := make([]Finding, 0, len(doc.Findings))
	for i, f := range doc.Findings {
		if !idRe.MatchString(f.ID) {
			return nil, fmt.Errorf("finding %d has invalid id %q", i+1, f.ID)
		}
		if _, dup := seen[f.ID]; dup {
			return nil, fmt.Errorf("duplicate finding id %q", f.ID)
		}
		seen[f.ID] = struct{}{}

		title := untrusted.Sanitize(f.Title)
		switch {
		case title == "":
			return nil, fmt.Errorf("finding %q has an empty title", f.ID)
		case strings.Contains(title, "\n"):
			return nil, fmt.Errorf("finding %q has a multi-line title", f.ID)
		case len(title) > MaxTitleSize:
			return nil, fmt.Errorf("finding %q title is longer than %d bytes", f.ID, MaxTitleSize)
		}

		body := untrusted.Sanitize(f.Body)
		switch {
		case body == "":
			return nil, fmt.Errorf("finding %q has an empty body", f.ID)
		case len(body) > MaxBodySize:
			return nil, fmt.Errorf("finding %q body is longer than %d bytes", f.ID, MaxBodySize)
		}

		path := untrusted.Sanitize(f.Path)
		switch {
		case strings.Contains(path, "\n"):
			return nil, fmt.Errorf("finding %q has a multi-line path", f.ID)
		case len(path) > MaxPathSize:
			return nil, fmt.Errorf("finding %q path is longer than %d bytes", f.ID, MaxPathSize)
		}

		out = append(out, Finding{
			ID:    f.ID,
			Title: title,
			Body:  body,
			Path:  path,
		})
	}
	return out, nil
}

// readUntrusted returns the content of the file an agent wrote at path, or
// nil when there's none. It refuses a symlink or anything else that isn't a
// regular file, a file over maxSize, and one that isn't valid UTF-8.
func readUntrusted(path string, maxSize int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(maxSize)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSize {
		return nil, ErrTooLarge
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("findings file is not valid UTF-8")
	}
	return raw, nil
}

const (
	commentPrefix = "<!-- hl-agents finding "
	commentSuffix = " -->"
)

// Encode returns an HTML comment containing f encoded as JSON, safe to embed
// in a GitHub issue body. Any "--" or ">" inside the JSON is escaped using
// JSON unicode escapes so the content cannot close the HTML comment early.
func Encode(f Finding) (string, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("encode finding: %w", err)
	}
	// json.Marshal already escapes '<', '>', and '&' as \u003c, \u003e, \u0026.
	// Escape "--" as well (and '>' defensively) so no sequence can close the
	// HTML comment early.
	safe := strings.ReplaceAll(string(raw), "--", `\u002d\u002d`)
	safe = strings.ReplaceAll(safe, ">", `\u003e`)
	return commentPrefix + safe + commentSuffix, nil
}

// Decode extracts and decodes the finding embedded by Encode in body.
// It returns ok=false with a nil error when body does not contain a finding
// comment.
func Decode(body string) (Finding, bool, error) {
	start := strings.Index(body, commentPrefix)
	if start < 0 {
		return Finding{}, false, nil
	}
	rest := body[start+len(commentPrefix):]
	end := strings.Index(rest, commentSuffix)
	if end < 0 {
		return Finding{}, false, errors.New("unterminated finding comment")
	}
	payload := rest[:end]
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.DisallowUnknownFields()
	var f Finding
	if err := dec.Decode(&f); err != nil {
		return Finding{}, false, fmt.Errorf("decode finding: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Finding{}, false, errors.New("decode finding: data after the object")
	}
	return f, true, nil
}

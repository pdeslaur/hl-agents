package reportfindings

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// JSONFileName is the file the report_findings tool writes the findings to, in GuestDir.
const JSONFileName = "findings.json"

// Limits on JSONFileName.
const (
	// MaxSize is in bytes.
	MaxSize     = 256 << 10
	MaxFindings = 50
)

// ErrTooLarge is returned for findings over MaxSize.
var ErrTooLarge = fmt.Errorf("the findings are larger than %d bytes", MaxSize)

const idPattern = `^[a-z0-9][a-z0-9-]{0,63}$`

var idRe = regexp.MustCompile(idPattern)

// Finding is one problem that an audit found.
type Finding struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Path  string `json:"path,omitempty"`
}

type report struct {
	Findings []Finding `json:"findings"`
}

// ReadJSON returns the sanitized findings in dir, nil without a file and empty for a report without findings. It refuses
// anything that isn't a regular file, such as a symlink, a file over MaxSize, and one that breaks the tool's rules.
func ReadJSON(dir string) ([]Finding, error) {
	raw, err := untrusted.ReadFile(filepath.Join(dir, JSONFileName), MaxSize)
	if errors.Is(err, untrusted.ErrTooLarge) {
		return nil, ErrTooLarge
	}
	if errors.Is(err, untrusted.ErrInvalidUTF8) {
		return nil, errors.New("the findings are not valid UTF-8")
	}
	if raw == nil || err != nil {
		return nil, err
	}
	var r report
	if err := untrusted.DecodeJSON(raw, &r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", JSONFileName, err)
	}
	return r.sanitize()
}

// sanitize checks the sanitized text, which can be longer, on both the host and the tool, so the host accepts what the
// tool did.
func (r report) sanitize() ([]Finding, error) {
	if r.Findings == nil {
		return nil, errors.New("the findings array is missing")
	}
	if n := len(r.Findings); n > MaxFindings {
		return nil, fmt.Errorf("there are %d findings, want at most %d", n, MaxFindings)
	}
	seen := make(map[string]bool, len(r.Findings))
	out := make([]Finding, 0, len(r.Findings))
	for i, f := range r.Findings {
		if !idRe.MatchString(f.ID) {
			return nil, fmt.Errorf("finding %d has invalid id %q, want 1 to 64 lowercase letters, digits and hyphens that don't start with a hyphen", i+1, f.ID)
		}
		if seen[f.ID] {
			return nil, fmt.Errorf("duplicate finding id %q", f.ID)
		}
		seen[f.ID] = true
		f.Title, f.Body, f.Path = untrusted.Sanitize(f.Title), untrusted.Sanitize(f.Body), untrusted.Sanitize(f.Path)
		if err := untrusted.CheckFinding(f.Title, f.Body, f.Path); err != nil {
			return nil, fmt.Errorf("finding %q %w", f.ID, err)
		}
		out = append(out, f)
	}
	return out, nil
}

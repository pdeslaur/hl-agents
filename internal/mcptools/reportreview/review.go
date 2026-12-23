package reportreview

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// FileName is the file the report_review tool writes the review to, in GuestDir.
const FileName = "findings.json"

// Limits on the untrusted review file and its entries. Sizes are in bytes.
const (
	MaxSize        = 256 << 10
	MaxFindings    = 200
	MaxSummarySize = 2048
)

var (
	// ErrTooLarge is returned for a review over MaxSize.
	ErrTooLarge = fmt.Errorf("the review is larger than %d bytes", MaxSize)
	// ErrContainsSecret is returned when the review file contains the run's GitHub token.
	ErrContainsSecret = errors.New("review file contains the run's GitHub token")
)

// Review is what an agent reports about a pull request.
type Review struct {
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

// ReadFile reads and validates FileName in dir, and returns nil when it doesn't exist. It refuses symlinks,
// special files, files over the limits and files that contain secret, the run's GitHub token. When secret is empty,
// it refuses any token like it. Errors never repeat untrusted content.
func ReadFile(dir, secret string) (*Review, error) {
	raw, err := untrusted.ReadFile(filepath.Join(dir, FileName), MaxSize)
	if err != nil {
		return nil, classifyReadError(err)
	}
	if raw == nil {
		return nil, nil
	}
	if untrusted.HasGuestToken(string(raw), secret) {
		return nil, ErrContainsSecret
	}

	var r Review
	if err := untrusted.DecodeJSON(raw, &r); err != nil {
		return nil, classifyDecodeError(err)
	}
	res, err := r.sanitize()
	if err != nil {
		return nil, err
	}
	// Again on the final text: decoding JSON and dropping control characters can put a split secret back together.
	if res.containsSecret(secret) {
		return nil, ErrContainsSecret
	}
	return res, nil
}

// sanitize returns r with its text sanitized, and rejects r if it breaks a rule. The host and the tool both check the
// sanitized text, which can be longer, so the host accepts what the tool did. The host publishes the errors, so they
// never repeat untrusted content.
func (r Review) sanitize() (*Review, error) {
	if r.Findings == nil {
		return nil, errors.New("the findings array is missing")
	}
	if n := len(r.Findings); n > MaxFindings {
		return nil, fmt.Errorf("there are %d findings, want at most %d", n, MaxFindings)
	}
	summary := untrusted.Sanitize(r.Summary)
	if len(summary) > MaxSummarySize {
		return nil, fmt.Errorf("the summary is longer than %d bytes", MaxSummarySize)
	}

	out := make([]Finding, 0, len(r.Findings))
	for i, f := range r.Findings {
		f.Title, f.Body, f.Path = untrusted.Sanitize(f.Title), untrusted.Sanitize(f.Body), untrusted.Sanitize(f.Path)
		for strings.HasPrefix(f.Path, "./") {
			f.Path = strings.TrimPrefix(f.Path, "./")
		}
		if err := untrusted.CheckFinding(f.Title, f.Body, f.Path); err != nil {
			return nil, fmt.Errorf("finding %d %w", i+1, err)
		}
		if f.Line < 0 {
			return nil, fmt.Errorf("finding %d has a negative line number", i+1)
		}
		if f.Line > 0 && f.Path == "" {
			return nil, fmt.Errorf("finding %d sets a line number without a path", i+1)
		}
		out = append(out, f)
	}
	return &Review{Summary: summary, Findings: out}, nil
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

func classifyDecodeError(err error) error {
	switch {
	case errors.Is(err, untrusted.ErrTrailingData):
		return errors.New("review file has trailing data after the JSON object")
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return errors.New("review file contains an unknown JSON field")
	default:
		return errors.New("review file is not valid JSON")
	}
}

// containsSecret reports whether any text field of r has secret, or any token like it when secret is empty.
func (r *Review) containsSecret(secret string) bool {
	if untrusted.HasGuestToken(r.Summary, secret) {
		return true
	}
	for _, f := range r.Findings {
		if untrusted.HasGuestToken(f.Title, secret) || untrusted.HasGuestToken(f.Body, secret) || untrusted.HasGuestToken(f.Path, secret) {
			return true
		}
	}
	return false
}

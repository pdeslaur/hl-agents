package githubpaths

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// PriorFindingsFileName is the file listing open managed findings written by the host
// before boot, in reportfindings.GuestDir.
const PriorFindingsFileName = "prior.json"

// WritePriorFindings writes prior findings to PriorFindingsFileName in dir using the same
// {"findings": [...]} envelope as reportfindings.JSONFileName.
func WritePriorFindings(dir string, prior []reportfindings.Finding) error {
	if prior == nil {
		prior = []reportfindings.Finding{}
	}
	doc := struct {
		Findings []reportfindings.Finding `json:"findings"`
	}{
		Findings: prior,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", PriorFindingsFileName, err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(filepath.Join(dir, PriorFindingsFileName), raw, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", PriorFindingsFileName, err)
	}
	return nil
}

const (
	commentPrefix = "<!-- hl-agents finding "
	commentSuffix = " -->"
)

// EncodeFinding returns an HTML comment containing f encoded as JSON, safe to embed
// in a GitHub issue body. Any "--" or ">" inside the JSON is escaped using
// JSON unicode escapes so the content cannot close the HTML comment early.
func EncodeFinding(f reportfindings.Finding) (string, error) {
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

// DecodeFinding extracts and decodes the finding embedded by EncodeFinding in body.
// It returns ok=false with a nil error when body does not contain a finding
// comment.
func DecodeFinding(body string) (reportfindings.Finding, bool, error) {
	start := strings.Index(body, commentPrefix)
	if start < 0 {
		return reportfindings.Finding{}, false, nil
	}
	rest := body[start+len(commentPrefix):]
	end := strings.Index(rest, commentSuffix)
	if end < 0 {
		return reportfindings.Finding{}, false, errors.New("unterminated finding comment")
	}
	var f reportfindings.Finding
	if err := untrusted.DecodeJSON([]byte(rest[:end]), &f); err != nil {
		return reportfindings.Finding{}, false, fmt.Errorf("decode finding: %w", err)
	}
	return f, true, nil
}

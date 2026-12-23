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

// PriorFindingsFileName is the file in reportfindings.GuestDir that lists the open findings before the run starts.
const PriorFindingsFileName = "prior.json"

// WritePriorFindings writes prior to PriorFindingsFileName in dir, in the format of reportfindings.JSONFileName.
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

// EncodeFinding returns f as JSON in an HTML comment for an issue body. It escapes "--" and ">", so the content can't
// close the comment early.
func EncodeFinding(f reportfindings.Finding) (string, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("encode finding: %w", err)
	}
	// json.Marshal already escapes '>', so replacing it here is only defensive.
	safe := strings.ReplaceAll(string(raw), "--", `\u002d\u002d`)
	safe = strings.ReplaceAll(safe, ">", `\u003e`)
	return commentPrefix + safe + commentSuffix, nil
}

// DecodeFinding returns the finding that EncodeFinding put in body, and false with a nil error when there's none.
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

package reportfindings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

func arguments(t *testing.T, findings []Finding) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(report{Findings: findings})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseRejects(t *testing.T) {
	var tooLarge []Finding
	for i := range MaxSize/untrusted.MaxBodySize + 1 {
		tooLarge = append(tooLarge, Finding{ID: fmt.Sprint(i), Title: "t", Body: strings.Repeat("b", untrusted.MaxBodySize)})
	}
	for name, tc := range map[string]struct {
		args json.RawMessage
		want string
	}{
		"no findings array": {json.RawMessage(`{}`), "the findings array is missing"},
		"unknown field":     {json.RawMessage(`{"findings": [], "severity": "high"}`), `parse the arguments: json: unknown field "severity"`},
		"invalid id":        {arguments(t, []Finding{{ID: "Bad_ID", Title: "t", Body: "b"}}), `finding 1 has invalid id "Bad_ID", want 1 to 64 lowercase letters`},
		"too many":          {arguments(t, make([]Finding, MaxFindings+1)), "there are 51 findings, want at most 50"},
		"too large":         {arguments(t, tooLarge), ErrTooLarge.Error()},
		// The host refuses it, because it adds a zero-width space after each @.
		"too long once sanitized": {arguments(t, []Finding{{ID: "a", Title: "t", Body: strings.Repeat("@a", untrusted.MaxBodySize/2)}}), `finding "a" body is longer than`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Tool.Parse(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHostReadsWhatToolWrote(t *testing.T) {
	// Code that fits only while <, > and & aren't escaped.
	var code []Finding
	for i := range 7 {
		code = append(code, Finding{ID: fmt.Sprint(i), Title: "a < b && c > d", Body: strings.Repeat("<&>", untrusted.MaxBodySize/3)})
	}
	raw, err := Tool.Parse(arguments(t, code))
	if err != nil {
		t.Fatalf("Parse() err = %v, want none", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Tool.FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJSON(dir)
	if err != nil || len(got) != len(code) || got[0] != code[0] {
		t.Errorf("ReadJSON() = %d findings, %v, want the %d reported", len(got), err, len(code))
	}
}

func TestInstructions(t *testing.T) {
	for _, want := range []string{Name, "once the audit is done", "found nothing", "id they already have", "are closed", "secrets"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("Instructions don't mention %q", want)
		}
	}
	for _, unwanted := range []string{JSONFileName, GuestDir} {
		if strings.Contains(Instructions, unwanted) {
			t.Errorf("Instructions mention %q", unwanted)
		}
	}
}

package reportreview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

func arguments(t *testing.T, findings []Finding) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(Review{Findings: findings})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		args json.RawMessage
		want string
	}{
		"unknown field": {json.RawMessage(`{"findings": [], "conclusion": "success"}`), `parse the arguments: json: unknown field "conclusion"`},
		"too many":      {arguments(t, make([]Finding, MaxFindings+1)), "there are 201 findings, want at most 200"},
		"too large": {
			arguments(t, slices.Repeat([]Finding{{Title: "t", Body: strings.Repeat("b", untrusted.MaxBodySize)}}, MaxSize/untrusted.MaxBodySize)),
			ErrTooLarge.Error(),
		},
		// The host refuses it, because it adds a zero-width space after each @.
		"too long once sanitized": {arguments(t, []Finding{{Title: "t", Body: strings.Repeat("@a", untrusted.MaxBodySize/2)}}), "finding 1 body is longer than"},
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
	code := slices.Repeat([]Finding{{Title: "a < b && c > d", Body: strings.Repeat("<&>", untrusted.MaxBodySize/3), Path: "a.go", Line: 3, Blocking: true}}, 7)
	raw, err := Tool.Parse(arguments(t, code))
	if err != nil {
		t.Fatalf("Parse() err = %v, want none", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Tool.FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile(dir, "")
	if err != nil || !slices.Equal(got.Findings, code) {
		t.Errorf("ReadFile() = %+v, %v, want the %d findings reported", got, err, len(code))
	}
}

func TestInstructions(t *testing.T) {
	for _, want := range []string{Name, "once it's done", "found nothing", "blocking", "couldn't review", "secrets"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("Instructions don't mention %q", want)
		}
	}
	for _, unwanted := range []string{FileName, GuestDir} {
		if strings.Contains(Instructions, unwanted) {
			t.Errorf("Instructions mention %q", unwanted)
		}
	}
}

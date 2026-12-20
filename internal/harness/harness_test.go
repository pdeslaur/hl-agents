package harness

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/usage"
)

func TestLookup(t *testing.T) {
	for _, name := range []string{"", Claude} {
		if _, err := Lookup(name); err != nil {
			t.Errorf("Lookup(%q) = %v", name, err)
		}
	}
	if _, err := Lookup("agy"); err == nil || !strings.Contains(err.Error(), `unknown cli "agy"`) {
		t.Errorf(`Lookup("agy") = %v, want unknown cli`, err)
	}
}

func TestClaudeCommand(t *testing.T) {
	cli, _ := Lookup(Claude)
	if got := cli.TranscriptPath(); got != "/root/.claude/projects" {
		t.Errorf("TranscriptPath() = %q", got)
	}

	// Nothing asked: the command and prompt, as they are.
	base := []string{"claude", "-p"}
	got, err := cli.Command(base, "Fix #7", Options{})
	if err != nil || !slices.Equal(got, []string{"claude", "-p", "Fix #7"}) {
		t.Errorf("Command() = %q, %v", got, err)
	}
	got, err = cli.Command(base, "", Options{})
	if err != nil || !slices.Equal(got, base) {
		t.Errorf("Command() without a prompt = %q, %v", got, err)
	}

	// Everything asked: options after the prompt, each value one argument.
	got, err = cli.Command(base, "Fix #7", Options{Model: "opus", UsagePlan: usage.PlanClaude, Instructions: "Ask; don't guess"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || !slices.Equal(got[:5], []string{"claude", "-p", "Fix #7", "--model", "opus"}) ||
		got[5] != "--settings" || got[7] != "--append-system-prompt" || got[8] != "Ask; don't guess" {
		t.Fatalf("Command() = %q", got)
	}
	var settings struct {
		StatusLine struct{ Type, Command string }
	}
	if err := json.Unmarshal([]byte(got[6]), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.StatusLine.Type != "command" || settings.StatusLine.Command != usage.StatusLineCommand {
		t.Errorf("settings = %+v", settings)
	}
	if !slices.Equal(base, []string{"claude", "-p"}) {
		t.Errorf("Command() changed its input to %q", base)
	}
}

func TestClaudeCheck(t *testing.T) {
	cli, _ := Lookup(Claude)
	for name, tc := range map[string]struct {
		command []string
		o       Options
		want    string
	}{
		"nothing":            {[]string{"claude"}, Options{}, ""},
		"--model, no model":  {[]string{"claude", "--model", "haiku"}, Options{}, ""},
		"model":              {[]string{"claude"}, Options{Model: "claude-opus-5-5"}, ""},
		"model and --model":  {[]string{"claude", "--model", "haiku"}, Options{Model: "opus"}, "must not choose one with --model"},
		"model and --model=": {[]string{"claude", "--model=haiku"}, Options{Model: "opus"}, "must not choose one with --model"},
		"flag as model":      {[]string{"claude"}, Options{Model: "--dangerously-skip-permissions"}, "must not start with -"},
		"claude plan":        {[]string{"claude"}, Options{UsagePlan: usage.PlanClaude}, ""},
		"other plan":         {[]string{"claude"}, Options{UsagePlan: "gemini"}, `can't report usage for plan "gemini"`},
		"instructions":       {[]string{"claude"}, Options{Instructions: "Ask"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := cli.Check(tc.command, tc.o)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check() = %v, want %q", err, tc.want)
			}
			if _, cerr := cli.Command(tc.command, "", tc.o); (cerr == nil) != (err == nil) {
				t.Errorf("Command() = %v, but Check() = %v", cerr, err)
			}
		})
	}
}

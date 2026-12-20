package harness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
	if got := cli.SkillsPath(); got != "/root/.claude/skills" {
		t.Errorf("SkillsPath() = %q", got)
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

// TestClaudeFinishHooks runs the hooks with sh, as Claude Code would.
func TestClaudeFinishHooks(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "finished")
	cli, _ := Lookup(Claude)
	got, err := cli.Command([]string{"claude"}, "", Options{FinishFile: file})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1] != "--settings" {
		t.Fatalf("Command() = %q", got)
	}
	var settings struct {
		StatusLine *struct{}
		Hooks      map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal([]byte(got[2]), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.StatusLine != nil {
		t.Error("status line without a usage plan")
	}
	run := func(event, input string) {
		t.Helper()
		groups := settings.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 || groups[0].Matcher != "" || groups[0].Hooks[0].Type != "command" {
			t.Fatalf("%s hooks = %+v", event, groups)
		}
		cmd := exec.Command(sh, "-c", groups[0].Hooks[0].Command)
		cmd.Stdin = strings.NewReader(input)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("%s hook = %q, %v", event, out, err)
		}
	}
	finished := func() bool {
		_, err := os.Stat(file)
		return err == nil
	}

	for name, input := range map[string]string{
		"background task": `{"hook_event_name":"Stop","background_tasks":[{"id":"t1","type":"shell","status":"running"}],"session_crons":[]}`,
		"scheduled task":  `{"hook_event_name":"Stop","background_tasks":[],"session_crons":[{"id":"c1"}]}`,
		"no task list":    `{"hook_event_name":"Stop"}`,
	} {
		run("Stop", input)
		if finished() {
			t.Fatalf("Stop with %s reported finished", name)
		}
	}
	run("Stop", `{"hook_event_name":"Stop","stop_hook_active":false,"background_tasks":[],"session_crons":[]}`)
	if !finished() {
		t.Fatal("Stop with nothing left didn't report finished")
	}
	run("UserPromptSubmit", `{"prompt":"one more thing"}`)
	if finished() {
		t.Fatal("UserPromptSubmit didn't clear finished")
	}
	run("Stop", `{"background_tasks":[],"session_crons":[]}`)
	run("PreToolUse", `{"tool_name":"Bash"}`)
	if finished() {
		t.Fatal("PreToolUse didn't clear finished")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("hooks left %d files behind", len(entries))
	}
}

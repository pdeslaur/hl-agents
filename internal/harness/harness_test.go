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

// askServers has one tool, which ends the session.
var askServers = []MCPServer{{
	Name:         "hl-agents",
	Command:      []string{"/run/hl-agents/bin/hl-agentd", "mcp", "ask_question"},
	Tools:        []string{"ask_question"},
	Instructions: "Ask when you're stuck.",
	EndsSession:  []string{"ask_question"},
}}

// twoServers have three tools, two of which end the session.
var twoServers = []MCPServer{
	{
		Name:         "one",
		Command:      []string{"/bin/one", "serve"},
		Tools:        []string{"a", "b"},
		Instructions: "Use a or b.",
		EndsSession:  []string{"b"},
	},
	{
		Name:         "two",
		Command:      []string{"/bin/two"},
		Tools:        []string{"c"},
		Instructions: "Use c.",
		EndsSession:  []string{"c"},
	},
}

const twoServersConfig = `{"mcpServers":{"one":{"args":["serve"],"command":"/bin/one"},"two":{"args":[],"command":"/bin/two"}}}`

// skipWarning is the --settings of a Claude Code run that skips permissions and needs nothing else.
const skipWarning = `{"skipDangerousModePermissionPrompt":true}`

func TestLookup(t *testing.T) {
	for _, name := range []string{"", Claude, Agy} {
		if _, err := Lookup(name); err != nil {
			t.Errorf("Lookup(%q) = %v", name, err)
		}
	}
	if _, err := Lookup("gemini"); err == nil || !strings.Contains(err.Error(), `unknown cli "gemini"`) {
		t.Errorf(`Lookup("gemini") = %v, want unknown cli`, err)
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
	if files, err := cli.GuestFiles([]string{"claude"}, Options{MCPServers: askServers}); err != nil || len(files) != 0 {
		t.Errorf("GuestFiles() = %v, %v, want none", files, err)
	}

	base := []string{"claude", "-p"}
	got, err := cli.Command(base, "Fix #7", Options{})
	if err != nil || !slices.Equal(got, []string{"claude", "-p", "Fix #7", "--dangerously-skip-permissions", "--settings", skipWarning}) {
		t.Errorf("Command() = %q, %v", got, err)
	}
	got, err = cli.Command(base, "", Options{})
	if err != nil || !slices.Equal(got, []string{"claude", "-p", "--dangerously-skip-permissions", "--settings", skipWarning}) {
		t.Errorf("Command() without a prompt = %q, %v", got, err)
	}

	got, err = cli.Command(base, "Fix #7", Options{Model: "opus", UsagePlan: usage.PlanClaude})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 || !slices.Equal(got[:7], []string{"claude", "-p", "Fix #7", "--dangerously-skip-permissions", "--model", "opus", "--settings"}) {
		t.Fatalf("Command() = %q", got)
	}
	settings := claudeSettings(t, got[7])
	if settings.StatusLine.Type != "command" || settings.StatusLine.Command != usage.StatusLineCommand || len(settings.Permissions.Allow) != 0 {
		t.Errorf("settings = %+v", settings)
	}

	got, err = cli.Command(base, "Fix #7", Options{MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || !slices.Equal(got[:5], []string{"claude", "-p", "Fix #7", "--dangerously-skip-permissions", "--settings"}) ||
		got[7] != "--append-system-prompt" || got[8] != askServers[0].Instructions {
		t.Fatalf("Command() = %q", got)
	}
	settings = claudeSettings(t, got[5])
	if settings.StatusLine.Command != "" || !slices.Equal(settings.Permissions.Allow, []string{"mcp__hl-agents__ask_question"}) {
		t.Errorf("settings = %+v", settings)
	}
	mcp, ok := strings.CutPrefix(got[6], "--mcp-config=")
	if !ok {
		t.Fatalf("no --mcp-config=: %q", got[6])
	}
	var config struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal([]byte(mcp), &config); err != nil {
		t.Fatal(err)
	}
	if s := config.MCPServers["hl-agents"]; len(config.MCPServers) != 1 || s.Command != "/run/hl-agents/bin/hl-agentd" || !slices.Equal(s.Args, []string{"mcp", "ask_question"}) {
		t.Errorf("mcp config = %+v", config)
	}

	got, err = cli.Command(base, "Fix #7", Options{UsagePlan: usage.PlanClaude, MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || got[4] != "--settings" {
		t.Fatalf("Command() = %q", got)
	}
	settings = claudeSettings(t, got[5])
	if settings.StatusLine.Command != usage.StatusLineCommand || len(settings.Permissions.Allow) != 1 {
		t.Errorf("settings = %+v", settings)
	}
	if !slices.Equal(base, []string{"claude", "-p"}) {
		t.Errorf("Command() changed its input to %q", base)
	}
}

func TestClaudePermissions(t *testing.T) {
	cli, _ := Lookup(Claude)
	const skip = "--dangerously-skip-permissions"
	for name, tc := range map[string]struct {
		command []string
		want    []string
		skips   bool
	}{
		"default":         {[]string{"claude"}, []string{"claude", "Fix #7", skip}, true},
		"empty command":   {nil, []string{"Fix #7", skip}, true},
		"own skip":        {[]string{"claude", skip}, []string{"claude", skip, "Fix #7"}, true},
		"own mode":        {[]string{"claude", "--permission-mode", "plan"}, []string{"claude", "--permission-mode", "plan", "Fix #7"}, false},
		"own mode=":       {[]string{"claude", "--permission-mode=plan"}, []string{"claude", "--permission-mode=plan", "Fix #7"}, false},
		"own mode + skip": {[]string{"claude", "--permission-mode=plan", skip}, []string{"claude", "--permission-mode=plan", skip, "Fix #7"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := cli.Command(tc.command, "Fix #7", Options{MCPServers: askServers})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.Index(got, "--settings")
			if i < 0 || !slices.Equal(got[:i], tc.want) {
				t.Fatalf("Command() = %q, want %q before --settings", got, tc.want)
			}
			settings := claudeSettings(t, got[i+1])
			if settings.SkipDangerousModePermissionPrompt != tc.skips {
				t.Errorf("skipDangerousModePermissionPrompt = %v, want %v", settings.SkipDangerousModePermissionPrompt, tc.skips)
			}
			if want := []string{"mcp__hl-agents__ask_question"}; !slices.Equal(settings.Permissions.Allow, want) {
				t.Errorf("allowed tools = %q, want %q", settings.Permissions.Allow, want)
			}
		})
	}

	got, err := cli.Command([]string{"claude", "--permission-mode", "plan"}, "Fix #7", Options{})
	if want := []string{"claude", "--permission-mode", "plan", "Fix #7"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("Command() without tools = %q, %v, want %q", got, err, want)
	}
}

type claudeSettingsJSON struct {
	SkipDangerousModePermissionPrompt bool
	StatusLine                        struct{ Type, Command string }
	Permissions                       struct{ Allow []string }
}

func claudeSettings(t *testing.T, raw string) claudeSettingsJSON {
	t.Helper()
	var s claudeSettingsJSON
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestClaudeModel(t *testing.T) {
	cli, _ := Lookup(Claude)
	base := []string{"claude", "-p"}
	for _, tc := range []struct {
		model string
		want  string
	}{
		{"claude-opus", "opus"},
		{"claude-sonnet", "sonnet"},
		{"claude-haiku", "haiku"},
		{"claude-fable", "fable"},
		{"opus", "opus"},
		{"default", "default"},
		{"claude-opus-5-5", "claude-opus-5-5"},
		{"claude-sonnet-4-20250514", "claude-sonnet-4-20250514"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			got, err := cli.Command(base, "Fix #7", Options{Model: tc.model})
			if err != nil {
				t.Fatalf("Command() = %v", err)
			}
			want := []string{"claude", "-p", "Fix #7", "--dangerously-skip-permissions", "--model", tc.want, "--settings", skipWarning}
			if !slices.Equal(got, want) {
				t.Errorf("Command() = %q, want %q", got, want)
			}
		})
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
		"family opus":        {[]string{"claude"}, Options{Model: "claude-opus"}, ""},
		"family sonnet":      {[]string{"claude"}, Options{Model: "claude-sonnet"}, ""},
		"family haiku":       {[]string{"claude"}, Options{Model: "claude-haiku"}, ""},
		"family fable":       {[]string{"claude"}, Options{Model: "claude-fable"}, ""},
		"alias":              {[]string{"claude"}, Options{Model: "opus"}, ""},
		"non-family alias":   {[]string{"claude"}, Options{Model: "claude-default"}, "unknown Claude model"},
		"unknown family":     {[]string{"claude"}, Options{Model: "claude-opsu"}, "unknown Claude model"},
		"empty family":       {[]string{"claude"}, Options{Model: "claude-"}, "unknown Claude model"},
		"model and --model":  {[]string{"claude", "--model", "haiku"}, Options{Model: "opus"}, "must not choose one with --model"},
		"model and --model=": {[]string{"claude", "--model=haiku"}, Options{Model: "opus"}, "must not choose one with --model"},
		"flag as model":      {[]string{"claude"}, Options{Model: "--dangerously-skip-permissions"}, "must not start with -"},
		"claude plan":        {[]string{"claude"}, Options{UsagePlan: usage.PlanClaude}, ""},
		"other plan":         {[]string{"claude"}, Options{UsagePlan: "gemini"}, `can't report usage for plan "gemini"`},
		"questions":          {[]string{"claude"}, Options{MCPServers: askServers}, ""},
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
	if len(got) != 4 || got[2] != "--settings" {
		t.Fatalf("Command() = %q", got)
	}
	var settings struct {
		StatusLine *struct{}
		Hooks      map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal([]byte(got[3]), &settings); err != nil {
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

// TestClaudeQuestionHook checks that the question hook shares one --settings with the finish hooks.
func TestClaudeQuestionHook(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	cli, _ := Lookup(Claude)
	got, err := cli.Command([]string{"claude", "-p"}, "Fix #7", Options{MCPServers: askServers, FinishFile: "/run/hl-agents/finish/finished"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || got[4] != "--settings" || slices.Contains(got[5:], "--settings") {
		t.Fatalf("Command() = %q", got)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		}
		Permissions struct{ Allow []string }
	}
	if err := json.Unmarshal([]byte(got[5]), &settings); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"Stop", "UserPromptSubmit", "PreToolUse", "PostToolUse"} {
		if len(settings.Hooks[event]) != 1 {
			t.Errorf("%s hooks = %+v", event, settings.Hooks[event])
		}
	}
	if len(settings.Hooks) != 4 || len(settings.Permissions.Allow) != 1 {
		t.Errorf("settings = %+v", settings)
	}
	post := settings.Hooks["PostToolUse"]
	if len(post) != 1 || post[0].Matcher != "mcp__hl-agents__ask_question" || len(post[0].Hooks) != 1 || post[0].Hooks[0].Type != "command" {
		t.Fatalf("PostToolUse hooks = %+v", post)
	}
	cmd := exec.Command(sh, "-c", post[0].Hooks[0].Command)
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"PostToolUse","tool_name":"mcp__hl-agents__ask_question"}`)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Continue   *bool
		StopReason string
	}
	if err := json.Unmarshal(out, &res); err != nil || res.Continue == nil || *res.Continue || res.StopReason == "" {
		t.Errorf("PostToolUse hook = %q, %v", out, err)
	}

	got, err = cli.Command([]string{"claude"}, "", Options{FinishFile: "/run/hl-agents/finish/finished"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got[3], "PostToolUse") {
		t.Errorf("PostToolUse hook without questions: %s", got[3])
	}
}

func TestClaudeTwoServers(t *testing.T) {
	cli, _ := Lookup(Claude)
	got, err := cli.Command([]string{"claude", "-p"}, "Fix #7", Options{MCPServers: twoServers})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || !slices.Equal(got[6:], []string{"--mcp-config=" + twoServersConfig, "--append-system-prompt", "Use a or b.\n\nUse c."}) {
		t.Fatalf("Command() = %q, want both servers and their instructions", got)
	}
	var settings struct {
		Hooks       struct{ PostToolUse []struct{ Matcher string } }
		Permissions struct{ Allow []string }
	}
	if err := json.Unmarshal([]byte(got[5]), &settings); err != nil {
		t.Fatal(err)
	}
	if want := []string{"mcp__one__a", "mcp__one__b", "mcp__two__c"}; !slices.Equal(settings.Permissions.Allow, want) {
		t.Errorf("allowed tools = %q, want %q", settings.Permissions.Allow, want)
	}
	if h := settings.Hooks.PostToolUse; len(h) != 2 || h[0].Matcher != "mcp__one__b" || h[1].Matcher != "mcp__two__c" {
		t.Errorf("PostToolUse hooks = %+v, want one for b and one for c", h)
	}
}

func TestAgyTwoServers(t *testing.T) {
	cli, _ := Lookup(Agy)
	o := Options{MCPServers: twoServers}
	files, err := cli.GuestFiles([]string{"agy", "-p"}, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files["/root/.gemini/config/mcp_config.json"]); got != twoServersConfig {
		t.Errorf("mcp config = %s, want %s", got, twoServersConfig)
	}
	got, err := cli.Command([]string{"agy", "-p"}, "Fix #7", o)
	want := []string{"agy", "-p", "Fix #7\n\nUse a or b.\n\nUse c.", "--dangerously-skip-permissions",
		"--settings", `{"permissions":{"allow":["mcp(one/a)","mcp(one/b)","mcp(two/c)"]}}`}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Command() = %q, %v, want %q", got, err, want)
	}
}

func TestAgyCommand(t *testing.T) {
	cli, _ := Lookup(Agy)
	if got := cli.TranscriptPath(); got != "/root/.gemini/antigravity-cli/brain" {
		t.Errorf("TranscriptPath() = %q", got)
	}
	if got := cli.SkillsPath(); got != "/root/.gemini/antigravity-cli/skills" {
		t.Errorf("SkillsPath() = %q", got)
	}
	if dir, pattern := cli.Conversations(); dir != "/root/.gemini/antigravity-cli/conversations" || pattern != "*.db" {
		t.Errorf("Conversations() = %q, %q", dir, pattern)
	}
	if files, err := cli.GuestFiles([]string{"agy", "-p"}, Options{}); err != nil || len(files) != 0 {
		t.Errorf("GuestFiles() = %v, %v, want none", files, err)
	}
	files, err := cli.GuestFiles([]string{"agy", "-p"}, Options{MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	rawMCP, ok := files["/root/.gemini/config/mcp_config.json"]
	if len(files) != 1 || !ok {
		t.Fatalf("GuestFiles(Questions) keys = %v", files)
	}
	var mcpConfig struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal(rawMCP, &mcpConfig); err != nil {
		t.Fatal(err)
	}
	if s := mcpConfig.MCPServers["hl-agents"]; len(mcpConfig.MCPServers) != 1 || s.Command != "/run/hl-agents/bin/hl-agentd" || !slices.Equal(s.Args, []string{"mcp", "ask_question"}) {
		t.Errorf("mcp config = %+v", mcpConfig)
	}
	base := []string{"agy", "-p"}
	for name, tc := range map[string]struct {
		command []string
		o       Options
		want    []string
	}{
		"no model":           {base, Options{}, []string{"agy", "-p", "Fix #7", "--dangerously-skip-permissions"}},
		"model":              {base, Options{Model: "gemini-3-pro"}, []string{"agy", "-p", "Fix #7", "--dangerously-skip-permissions", "--model", "gemini-3-pro"}},
		"finishing":          {base, Options{FinishFile: "/run/hl-agents/finish/finished"}, []string{"agy", "-p", "Fix #7", "--dangerously-skip-permissions"}},
		"own mode":           {[]string{"agy", "--mode", "plan", "-p"}, Options{}, []string{"agy", "--mode", "plan", "-p", "Fix #7"}},
		"own mode=":          {[]string{"agy", "--mode=plan", "-p"}, Options{}, []string{"agy", "--mode=plan", "-p", "Fix #7"}},
		"flags only":         {[]string{"-p"}, Options{}, []string{"-p", "Fix #7", "--dangerously-skip-permissions"}},
		"interactive":        {[]string{"agy"}, Options{}, []string{"agy", "-i", "Fix #7", "--dangerously-skip-permissions"}},
		"empty command":      {nil, Options{Model: "gemini-3-pro"}, []string{"-i", "Fix #7", "--dangerously-skip-permissions", "--model", "gemini-3-pro"}},
		"interactive + mode": {[]string{"--mode", "plan"}, Options{}, []string{"--mode", "plan", "-i", "Fix #7"}},
		"own skip":           {[]string{"agy", "--dangerously-skip-permissions", "-p"}, Options{}, []string{"agy", "--dangerously-skip-permissions", "-p", "Fix #7"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := cli.Command(tc.command, "Fix #7", tc.o)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("Command() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
	got, err := cli.Command(base, "Fix #7", Options{Model: "gemini-3-pro", MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := []string{"agy", "-p", "Fix #7\n\n" + askServers[0].Instructions, "--dangerously-skip-permissions", "--model", "gemini-3-pro", "--settings"}
	if len(got) != len(wantPrefix)+1 || !slices.Equal(got[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("Command(Questions) = %q", got)
	}
	var settings struct {
		Permissions struct{ Allow []string }
	}
	if err := json.Unmarshal([]byte(got[len(wantPrefix)]), &settings); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(settings.Permissions.Allow, []string{"mcp(hl-agents/ask_question)"}) {
		t.Errorf("settings = %+v", settings)
	}
	got, err = cli.Command([]string{"agy", "--mode", "auto", "-p"}, "Fix #7", Options{MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	wantModePrefix := []string{"agy", "--mode", "auto", "-p", "Fix #7\n\n" + askServers[0].Instructions, "--settings"}
	if len(got) != len(wantModePrefix)+1 || !slices.Equal(got[:len(wantModePrefix)], wantModePrefix) {
		t.Fatalf("Command(--mode auto, Questions) = %q", got)
	}
	var modeSettings struct {
		Permissions struct{ Allow []string }
	}
	if err := json.Unmarshal([]byte(got[len(wantModePrefix)]), &modeSettings); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(modeSettings.Permissions.Allow, []string{"mcp(hl-agents/ask_question)"}) {
		t.Errorf("settings = %+v", modeSettings)
	}
	if !slices.Equal(base, []string{"agy", "-p"}) {
		t.Errorf("Command() changed its input to %q", base)
	}
	if _, err := cli.Command(base, "", Options{}); err == nil || !strings.Contains(err.Error(), "needs a prompt") {
		t.Errorf("Command() without a prompt = %v", err)
	}
	if _, err := cli.Command(base, "", Options{MCPServers: askServers}); err == nil || !strings.Contains(err.Error(), "needs a prompt") {
		t.Errorf("Command(Questions) without a prompt = %v", err)
	}
}

func TestAgyWithoutPrompt(t *testing.T) {
	cli, _ := Lookup(Agy)
	for _, tc := range []struct{ command, want []string }{
		{[]string{"agy"}, []string{"agy", "--dangerously-skip-permissions"}},
		{nil, []string{"--dangerously-skip-permissions"}},
		{[]string{"agy", "--mode", "plan", "--continue"}, []string{"agy", "--mode", "plan", "--continue"}},
	} {
		got, err := cli.Command(tc.command, "", Options{})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("Command(%q) without a prompt = %q, %v, want %q", tc.command, got, err, tc.want)
		}
	}
}

func TestAgyCheck(t *testing.T) {
	cli, _ := Lookup(Agy)
	for name, tc := range map[string]struct {
		command []string
		o       Options
		want    string
	}{
		"nothing":                   {[]string{"agy", "-p"}, Options{}, ""},
		"model":                     {[]string{"agy", "-p"}, Options{Model: "gemini-3-pro"}, ""},
		"finishing":                 {[]string{"agy", "-p"}, Options{FinishFile: "/run/hl-agents/finish/finished"}, ""},
		"no command":                {nil, Options{}, ""},
		"interactive":               {[]string{"agy", "--mode", "auto"}, Options{}, ""},
		"interactive, questions":    {[]string{"agy"}, Options{MCPServers: askServers}, ""},
		"-p not last":               {[]string{"agy", "-p", "--mode", "auto"}, Options{}, "-p at the end"},
		"-p twice":                  {[]string{"agy", "-p", "-p"}, Options{}, "-p at the end"},
		"--print":                   {[]string{"agy", "--print"}, Options{}, "-p at the end"},
		"--prompt=":                 {[]string{"agy", "--prompt=hi"}, Options{}, "-p at the end"},
		"-i":                        {[]string{"agy", "-i"}, Options{}, "must not pass -i"},
		"-i and -p":                 {[]string{"agy", "-i", "-p"}, Options{}, "must not pass -i"},
		"--prompt-interactive=":     {[]string{"agy", "--prompt-interactive=hi"}, Options{}, "must not pass --prompt-interactive"},
		"model and --model":         {[]string{"agy", "--model", "x", "-p"}, Options{Model: "y"}, "must not choose one with --model"},
		"model and --model=":        {[]string{"agy", "--model=x", "-p"}, Options{Model: "y"}, "must not choose one with --model"},
		"flag as model":             {[]string{"agy", "-p"}, Options{Model: "--dangerously-skip-permissions"}, "must not start with -"},
		"usage plan":                {[]string{"agy", "-p"}, Options{UsagePlan: usage.PlanClaude}, `can't report usage for plan "claude"`},
		"questions":                 {[]string{"agy", "-p"}, Options{MCPServers: askServers}, ""},
		"--settings, no questions":  {[]string{"agy", "--settings", "{}", "-p"}, Options{}, ""},
		"questions and --settings":  {[]string{"agy", "--settings", "{}", "-p"}, Options{MCPServers: askServers}, "must not pass --settings"},
		"questions and --settings=": {[]string{"agy", "--settings={}", "-p"}, Options{MCPServers: askServers}, "must not pass --settings"},
	} {
		t.Run(name, func(t *testing.T) {
			err := cli.Check(tc.command, tc.o)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check() = %v, want %q", err, tc.want)
			}
			if _, cerr := cli.Command(tc.command, "Fix #7", tc.o); (cerr == nil) != (err == nil) {
				t.Errorf("Command() = %v, but Check() = %v", cerr, err)
			}
		})
	}
}

func TestAgyFinishHooks(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const hooksPath = "/root/.gemini/config/hooks.json"
	dir := t.TempDir()
	file := filepath.Join(dir, "finished")
	cli, _ := Lookup(Agy)
	for name, tc := range map[string]struct {
		command []string
		o       Options
	}{
		"headless":       {[]string{"agy", "-p"}, Options{FinishFile: file}},
		"no finish file": {[]string{"agy"}, Options{}},
	} {
		if files, err := cli.GuestFiles(tc.command, tc.o); err != nil || len(files) != 0 {
			t.Errorf("GuestFiles() of %s = %v, %v, want none", name, files, err)
		}
	}
	files, err := cli.GuestFiles(nil, Options{FinishFile: file, MCPServers: askServers})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || len(files["/root/.gemini/config/mcp_config.json"]) == 0 {
		t.Errorf("GuestFiles() = %v, want the hooks and the MCP config", files)
	}

	type hook struct{ Type, Command string }
	var config map[string]struct {
		Stop, PreInvocation []hook
		PreToolUse          []struct {
			Matcher string
			Hooks   []hook
		}
	}
	if err := json.Unmarshal(files[hooksPath], &config); err != nil {
		t.Fatal(err)
	}
	hooks := config["hl-agents"]
	if len(config) != 1 || len(hooks.PreToolUse) != 1 || hooks.PreToolUse[0].Matcher != "*" {
		t.Fatalf("hooks = %s", files[hooksPath])
	}
	run := func(hooks []hook, input string) {
		t.Helper()
		if len(hooks) != 1 || hooks[0].Type != "command" {
			t.Fatalf("hooks = %+v, want one command", hooks)
		}
		cmd := exec.Command(sh, "-c", hooks[0].Command)
		cmd.Stdin = strings.NewReader(input)
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "{}" {
			t.Fatalf("hook = %q, %v, want {}", out, err)
		}
	}
	finished := func() bool {
		_, err := os.Stat(file)
		return err == nil
	}

	for name, input := range map[string]string{
		"a subagent at work": `{"conversationId":"a","rootConversationId":"a","fullyIdle":false,"terminationReason":"NO_TOOL_CALL"}`,
		"a subagent's end":   `{"conversationId":"b","rootConversationId":"a","fullyIdle":true,"terminationReason":"NO_TOOL_CALL"}`,
		"an error":           `{"conversationId":"a","rootConversationId":"a","fullyIdle":true,"terminationReason":"ERROR"}`,
		"no conversation":    `{"fullyIdle":true}`,
		"fields in a prompt": `{"conversationId":"a","rootConversationId":"a","lastUserInput":"\"fullyIdle\":true"}`,
	} {
		run(hooks.Stop, input)
		if finished() {
			t.Fatalf("Stop with %s reported finished", name)
		}
	}
	const done = `{"lastUserInput":"\"terminationReason\":\"ERROR\"","conversationId":"a","rootConversationId":"a","fullyIdle":true}`
	for name, resume := range map[string][]hook{"PreInvocation": hooks.PreInvocation, "PreToolUse": hooks.PreToolUse[0].Hooks} {
		run(hooks.Stop, done)
		if !finished() {
			t.Fatal("Stop with nothing left didn't report finished")
		}
		run(resume, `{"conversationId":"a"}`)
		if finished() {
			t.Fatalf("%s didn't clear finished", name)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("hooks left %d files behind", len(entries))
	}
}

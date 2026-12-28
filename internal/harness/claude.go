package harness

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/usage"
)

// claudeCode takes options after the prompt.
type claudeCode struct{}

func (claudeCode) TranscriptPath() string { return "/root/.claude/projects" }

func (c claudeCode) Conversations() (dir, pattern string) { return c.TranscriptPath(), "*/*.jsonl" }

func (claudeCode) SkillsPath() string { return "/root/.claude/skills" }

func (claudeCode) GuestFiles([]string, Options) (map[string][]byte, error) { return nil, nil }

// claudeFamilies are the model families Claude Code accepts as aliases for their latest version.
var claudeFamilies = []string{"opus", "sonnet", "haiku", "fable"}

// claudeModel maps claude-<family> to Claude Code's alias for it. It rejects other claude- names without a digit,
// so typos and other aliases such as claude-default don't pass through.
func claudeModel(model string) (string, error) {
	family, ok := strings.CutPrefix(model, "claude-")
	if !ok {
		return model, nil
	}
	if slices.Contains(claudeFamilies, family) {
		return family, nil
	}
	if !strings.ContainsAny(family, "0123456789") {
		return "", fmt.Errorf("unknown Claude model %q: use claude-opus, claude-sonnet, claude-haiku, claude-fable, or a full model name", model)
	}
	return model, nil
}

func (claudeCode) Check(command []string, o Options) error {
	if o.Model != "" {
		if strings.HasPrefix(o.Model, "-") {
			return fmt.Errorf("model %q must not start with -", o.Model)
		}
		if hasFlag(command, "--model") {
			return fmt.Errorf("model is set, so the command must not choose one with --model")
		}
		if _, err := claudeModel(o.Model); err != nil {
			return err
		}
	}
	if o.UsagePlan != "" && o.UsagePlan != usage.PlanClaude {
		return fmt.Errorf("cli %q can't report usage for plan %q", Claude, o.UsagePlan)
	}
	return nil
}

func (c claudeCode) Command(command []string, prompt string, o Options) ([]string, error) {
	if err := c.Check(command, o); err != nil {
		return nil, err
	}
	out := slices.Clone(command)
	if prompt != "" {
		out = append(out, prompt)
	}
	// Nobody can answer permission prompts, and the microVM is the isolation boundary.
	// The flag would override a --permission-mode in command.
	skipPermissions := hasFlag(command, "--dangerously-skip-permissions")
	if !skipPermissions && !hasFlag(command, "--permission-mode") {
		out = append(out, "--dangerously-skip-permissions")
		skipPermissions = true
	}
	if o.Model != "" {
		model, err := claudeModel(o.Model)
		if err != nil {
			return nil, err
		}
		out = append(out, "--model", model)
	}
	settings := map[string]any{}
	if skipPermissions {
		// Without it, an interactive run waits for someone to accept a warning about the flag.
		settings["skipDangerousModePermissionPrompt"] = true
	}
	if o.UsagePlan != "" {
		settings["statusLine"] = map[string]string{"type": "command", "command": usage.StatusLineCommand}
	}
	hooks := map[string]any{}
	if o.FinishFile != "" {
		maps.Copy(hooks, finishHooks(o.FinishFile))
	}
	if stop := stopHooks(o.MCPServers); len(stop) > 0 {
		hooks["PostToolUse"] = stop
	}
	if len(hooks) > 0 {
		settings["hooks"] = hooks
	}
	if allow := toolNames(o.MCPServers, claudeToolName); len(allow) > 0 {
		// Lets the tools run when command has its own --permission-mode. --allowedTools would take every argument after it.
		settings["permissions"] = map[string][]string{"allow": allow}
	}
	if len(settings) > 0 {
		raw, err := json.Marshal(settings)
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(raw))
	}
	if len(o.MCPServers) > 0 {
		raw, err := mcpConfig(o.MCPServers)
		if err != nil {
			return nil, err
		}
		// --mcp-config takes every argument after it, so its value goes in the same argument.
		out = append(out, "--mcp-config="+string(raw))
	}
	if text := instructions(o.MCPServers); text != "" {
		out = append(out, "--append-system-prompt", text)
	}
	return out, nil
}

func claudeToolName(server, tool string) string { return "mcp__" + server + "__" + tool }

// stopHooks end the turn, and with -p the session, after a tool in EndsSession, so the agent does nothing more.
// A failed call doesn't run PostToolUse, so the agent can try again.
func stopHooks(servers []MCPServer) []map[string]any {
	var hooks []map[string]any
	for _, s := range servers {
		for _, tool := range s.EndsSession {
			out := `{"continue":false,"stopReason":"` + tool + ` succeeded, so the session ends."}`
			hooks = append(hooks, map[string]any{
				"matcher": claudeToolName(s.Name, tool),
				"hooks":   []map[string]string{{"type": "command", "command": "echo '" + out + "'"}},
			})
		}
	}
	return hooks
}

// finishHooks create file when Claude Code ends its turn with no background or scheduled task left to wake it,
// and remove it on every prompt and tool call. Stop leaves file alone when its input doesn't list background
// tasks, so a version that doesn't report them is never closed.
func finishHooks(file string) map[string]any {
	stop := `i=$(cat); case "$i" in *'"session_crons":[{'*) exit 0;; esac; ` +
		`case "$i" in *'"background_tasks":[]'*) ` + writeFinishFile(file) + `;; esac`
	resume := "rm -f " + file
	hook := func(command string) []map[string]any {
		return []map[string]any{{"hooks": []map[string]string{{"type": "command", "command": command}}}}
	}
	return map[string]any{
		"Stop":             hook(stop),
		"UserPromptSubmit": hook(resume),
		"PreToolUse":       hook(resume),
	}
}

// writeFinishFile is a shell command that replaces file in one step.
func writeFinishFile(file string) string {
	return `t=` + path.Dir(file) + `/.$$; date +%s > "$t" && mv "$t" ` + file
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

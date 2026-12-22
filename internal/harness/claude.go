package harness

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/usage"
)

// claudeCode is Claude Code. It takes options after the prompt.
type claudeCode struct{}

func (claudeCode) TranscriptPath() string { return "/root/.claude/projects" }

func (claudeCode) SkillsPath() string { return "/root/.claude/skills" }

func (claudeCode) GuestFiles(Options) (map[string][]byte, error) { return nil, nil }

// claudeFamilies are the model families Claude Code accepts as aliases for
// their latest version, so claude-<family> maps to <family>.
var claudeFamilies = []string{"opus", "sonnet", "haiku", "fable"}

// claudeModel maps a versionless claude-<family> name to Claude Code's family
// alias, and leaves full names and Claude Code's own aliases alone. Other
// claude- names without a digit are rejected so typos and non-family aliases
// such as claude-default don't pass through.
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
	// A family name such as claude-opus maps to Claude Code's alias for the
	// latest model of that family, while a full model name stays fixed.
	if o.Model != "" {
		model, err := claudeModel(o.Model)
		if err != nil {
			return nil, err
		}
		out = append(out, "--model", model)
	}
	settings := map[string]any{}
	if o.UsagePlan != "" {
		settings["statusLine"] = map[string]string{"type": "command", "command": usage.StatusLineCommand}
	}
	hooks := map[string]any{}
	if o.FinishFile != "" {
		maps.Copy(hooks, finishHooks(o.FinishFile))
	}
	if o.Questions {
		hooks["PostToolUse"] = stopAfterQuestion()
	}
	if len(hooks) > 0 {
		settings["hooks"] = hooks
	}
	if o.Questions {
		// Allowed here rather than with --allowedTools, which takes every
		// argument after it, so the tool works without
		// --dangerously-skip-permissions.
		settings["permissions"] = map[string][]string{"allow": {questionTool}}
	}
	if len(settings) > 0 {
		raw, err := json.Marshal(settings)
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(raw))
	}
	if o.Questions {
		raw, err := questionMCPConfig()
		if err != nil {
			return nil, err
		}
		// --mcp-config takes every argument after it, so its value goes in
		// the same argument.
		out = append(out, "--mcp-config="+string(raw), "--append-system-prompt", question.Instructions)
	}
	return out, nil
}

// questionMCPConfig returns the MCP server configuration JSON for the question
// tool. Both Claude Code and agy accept this schema.
func questionMCPConfig() ([]byte, error) {
	return json.Marshal(map[string]any{"mcpServers": map[string]any{
		question.ServerName: map[string]any{
			"command": question.ToolBinary,
			"args":    []string{question.ToolCommand},
		},
	}})
}

// questionTool is the name Claude Code gives the question tool.
const questionTool = "mcp__" + question.ServerName + "__" + question.ToolName

// stopAfterQuestion ends Claude Code once the question tool has run: with
// -p it exits, and an interactive session stops its turn without another
// tool call, so the agent doesn't push after asking. A failed call, such as
// one with invalid arguments, doesn't run PostToolUse, so the agent can try
// again.
func stopAfterQuestion() []map[string]any {
	out := `{"continue":false,"stopReason":"The question was asked, so the session ends."}`
	return []map[string]any{{
		"matcher": questionTool,
		"hooks":   []map[string]string{{"type": "command", "command": "echo '" + out + "'"}},
	}}
}

// finishHooks report that Claude Code is finished at file. Stop runs when it
// ends its turn: it creates file only when no background task, such as a test
// run it started, is still going, and no scheduled task can wake it. Stop
// leaves file alone when its input doesn't list background tasks, so a
// version that doesn't report them is never closed. A prompt, from a person
// or a background agent reporting back, and every tool call remove file.
func finishHooks(file string) map[string]any {
	dir := path.Dir(file)
	stop := `i=$(cat); case "$i" in *'"session_crons":[{'*) exit 0;; esac; ` +
		`case "$i" in *'"background_tasks":[]'*) t=` + dir + `/.$$; date +%s > "$t" && mv "$t" ` + file + `;; esac`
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

// hasFlag reports whether args has flag, on its own or as flag=value.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

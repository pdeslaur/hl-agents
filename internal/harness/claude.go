package harness

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/usage"
)

// claudeCode is Claude Code. It takes options after the prompt.
type claudeCode struct{}

func (claudeCode) TranscriptPath() string { return "/root/.claude/projects" }

func (claudeCode) SkillsPath() string { return "/root/.claude/skills" }

func (claudeCode) Check(command []string, o Options) error {
	if o.Model != "" {
		if strings.HasPrefix(o.Model, "-") {
			return fmt.Errorf("model %q must not start with -", o.Model)
		}
		if hasFlag(command, "--model") {
			return fmt.Errorf("model is set, so the command must not choose one with --model")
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
	// An alias such as opus follows the latest model of its family, while a
	// full model name stays fixed.
	if o.Model != "" {
		out = append(out, "--model", o.Model)
	}
	settings := map[string]any{}
	if o.UsagePlan != "" {
		settings["statusLine"] = map[string]string{"type": "command", "command": usage.StatusLineCommand}
	}
	if o.FinishFile != "" {
		settings["hooks"] = finishHooks(o.FinishFile)
	}
	if len(settings) > 0 {
		raw, err := json.Marshal(settings)
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(raw))
	}
	if o.Instructions != "" {
		out = append(out, "--append-system-prompt", o.Instructions)
	}
	return out, nil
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

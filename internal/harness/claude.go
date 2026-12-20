package harness

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/usage"
)

// claudeCode is Claude Code. It takes options after the prompt.
type claudeCode struct{}

func (claudeCode) TranscriptPath() string { return "/root/.claude/projects" }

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
	if o.UsagePlan != "" {
		settings, err := json.Marshal(map[string]any{
			"statusLine": map[string]string{"type": "command", "command": usage.StatusLineCommand},
		})
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(settings))
	}
	if o.Instructions != "" {
		out = append(out, "--append-system-prompt", o.Instructions)
	}
	return out, nil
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

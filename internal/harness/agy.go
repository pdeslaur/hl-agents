package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/usage"
)

// Agy is the Antigravity CLI, which runs on a Google AI plan.
const Agy = "agy"

// agyMCPConfigPath is where agy reads its global MCP server configuration.
const agyMCPConfigPath = "/root/.gemini/config/mcp_config.json"

// agyQuestionTool is the permission string agy uses for the question tool.
const agyQuestionTool = "mcp(" + question.ServerName + "/" + question.ToolName + ")"

// agy is the Antigravity CLI in print mode: it runs once with the prompt,
// which must directly follow -p, and exits when it's done.
type agy struct{}

// TranscriptPath is where agy keeps each conversation, one folder each.
func (agy) TranscriptPath() string { return "/root/.gemini/antigravity-cli/brain" }

// SkillsPath is the folder of skills only the CLI reads, ahead of any other.
func (agy) SkillsPath() string { return "/root/.gemini/antigravity-cli/skills" }

// GuestFiles returns agy's global MCP config when questions are on, or nil.
func (agy) GuestFiles(o Options) (map[string][]byte, error) {
	if !o.Questions {
		return nil, nil
	}
	raw, err := questionMCPConfig()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{agyMCPConfigPath: raw}, nil
}

// Check rejects what agy can't do, such as reporting usage for another plan,
// or flags that conflict with options. hl-agentd checks the Google plan's
// usage itself, so that needs no report. FinishFile is accepted and needs
// nothing: with -p, agy exits once it's done, which ends the session.
func (agy) Check(command []string, o Options) error {
	if len(command) == 0 || command[len(command)-1] != "-p" {
		return fmt.Errorf("cli %q needs a command that ends with -p, such as [\"agy\", \"-p\"], so the prompt follows it", Agy)
	}
	if o.Model != "" {
		if strings.HasPrefix(o.Model, "-") {
			return fmt.Errorf("model %q must not start with -", o.Model)
		}
		if hasFlag(command, "--model") {
			return fmt.Errorf("model is set, so the command must not choose one with --model")
		}
	}
	if o.UsagePlan != "" {
		return fmt.Errorf("cli %q can't report usage for plan %q, so its usageLimit must use plan %q", Agy, o.UsagePlan, usage.PlanGoogle)
	}
	if o.Questions && hasFlag(command, "--settings") {
		return fmt.Errorf("questions are on, so the command must not pass --settings")
	}
	return nil
}

func (a agy) Command(command []string, prompt string, o Options) ([]string, error) {
	if err := a.Check(command, o); err != nil {
		return nil, err
	}
	if prompt == "" {
		return nil, errors.New(`cli "agy" needs a prompt`)
	}
	if o.Questions {
		prompt += "\n\n" + question.Instructions
	}
	out := append(slices.Clone(command), prompt)
	// --dangerously-skip-permissions runs without asking, which an
	// unattended run needs; the microVM is the isolation boundary. The
	// command can choose a mode instead, and --dangerously-skip-permissions
	// would override --mode, so only add it when neither is set.
	if !hasFlag(command, "--mode") && !hasFlag(command, "--dangerously-skip-permissions") {
		out = append(out, "--dangerously-skip-permissions")
	}
	if o.Model != "" {
		out = append(out, "--model", o.Model)
	}
	if o.Questions {
		// Allow the question tool explicitly so it still works when the
		// command sets --mode (for example --mode auto, which denies MCP
		// tools in -p mode).
		raw, err := json.Marshal(map[string]any{
			"permissions": map[string][]string{"allow": {agyQuestionTool}},
		})
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(raw))
	}
	return out, nil
}

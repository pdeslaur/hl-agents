package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/usage"
)

// Agy is the Antigravity CLI, which runs on a Google AI plan.
const Agy = "agy"

const agyMCPConfigPath = "/root/.gemini/config/mcp_config.json"

func agyToolName(server, tool string) string { return "mcp(" + server + "/" + tool + ")" }

// agy runs once with the prompt, which must directly follow -p, and exits when it's done.
type agy struct{}

func (agy) TranscriptPath() string { return "/root/.gemini/antigravity-cli/brain" }

// SkillsPath is the folder of skills only the CLI reads, ahead of any other.
func (agy) SkillsPath() string { return "/root/.gemini/antigravity-cli/skills" }

func (agy) GuestFiles(o Options) (map[string][]byte, error) {
	if len(o.MCPServers) == 0 {
		return nil, nil
	}
	raw, err := mcpConfig(o.MCPServers)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{agyMCPConfigPath: raw}, nil
}

// Check asks nothing of the run for the Google plan's usage, which hl-agentd checks itself, or for
// FinishFile, because agy -p exits once it's done.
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
	if len(o.MCPServers) > 0 && hasFlag(command, "--settings") {
		return fmt.Errorf("the run gets MCP tools, so the command must not pass --settings")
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
	if text := instructions(o.MCPServers); text != "" {
		prompt += "\n\n" + text
	}
	out := append(slices.Clone(command), prompt)
	// Nobody can answer permission prompts, and the microVM is the isolation boundary.
	// The flag would override a --mode in command.
	if !hasFlag(command, "--mode") && !hasFlag(command, "--dangerously-skip-permissions") {
		out = append(out, "--dangerously-skip-permissions")
	}
	if o.Model != "" {
		out = append(out, "--model", o.Model)
	}
	if allow := toolNames(o.MCPServers, agyToolName); len(allow) > 0 {
		// Allowed explicitly, because a mode such as --mode auto denies MCP tools with -p.
		raw, err := json.Marshal(map[string]any{
			"permissions": map[string][]string{"allow": allow},
		})
		if err != nil {
			return nil, err
		}
		out = append(out, "--settings", string(raw))
	}
	return out, nil
}

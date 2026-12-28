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

const (
	agyMCPConfigPath = "/root/.gemini/config/mcp_config.json"
	agyHooksPath     = "/root/.gemini/config/hooks.json"
)

func agyToolName(server, tool string) string { return "mcp(" + server + "/" + tool + ")" }

// agy runs once with the prompt and exits when command ends with -p, which the prompt must directly follow.
// Otherwise it opens its interface, starts on the prompt if there is one, and stays open.
type agy struct{}

func agyHeadless(command []string) bool {
	return len(command) > 0 && command[len(command)-1] == "-p"
}

func (agy) TranscriptPath() string { return "/root/.gemini/antigravity-cli/brain" }

func (agy) Conversations() (dir, pattern string) {
	return "/root/.gemini/antigravity-cli/conversations", "*.db"
}

// SkillsPath is the folder of skills only the CLI reads, ahead of any other.
func (agy) SkillsPath() string { return "/root/.gemini/antigravity-cli/skills" }

func (agy) GuestFiles(command []string, o Options) (map[string][]byte, error) {
	files := map[string][]byte{}
	if len(o.MCPServers) > 0 {
		raw, err := mcpConfig(o.MCPServers)
		if err != nil {
			return nil, err
		}
		files[agyMCPConfigPath] = raw
	}
	if o.FinishFile != "" && !agyHeadless(command) {
		raw, err := json.Marshal(map[string]any{"hl-agents": agyFinishHooks(o.FinishFile)})
		if err != nil {
			return nil, err
		}
		files[agyHooksPath] = raw
	}
	return files, nil
}

// Check asks nothing of the run for the Google plan's usage, which hl-agentd checks itself.
func (agy) Check(command []string, o Options) error {
	options := command
	if agyHeadless(command) {
		options = command[:len(command)-1]
	}
	for _, flag := range []string{"-p", "--print", "--prompt"} {
		if hasFlag(options, flag) {
			return fmt.Errorf("cli %q can only have %s as -p at the end of the command, so the prompt follows it", Agy, flag)
		}
	}
	for _, flag := range []string{"-i", "--prompt-interactive"} {
		if hasFlag(options, flag) {
			return fmt.Errorf("the command must not pass %s, which hl-agentd adds before the prompt when it doesn't end with -p", flag)
		}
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
	headless := agyHeadless(command)
	if headless && prompt == "" {
		return nil, errors.New(`cli "agy" needs a prompt with -p`)
	}
	out := slices.Clone(command)
	if prompt != "" {
		if text := instructions(o.MCPServers); text != "" {
			prompt += "\n\n" + text
		}
		if !headless {
			out = append(out, "-i")
		}
		out = append(out, prompt)
	}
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

// agyFinishHooks create file when the main agent ends its turn without an error and nothing is left running, and
// remove it on every model and tool call. A subagent's Stop says that everything is idle while others still work, so
// it doesn't count. The input holds text from the prompt with its quotes escaped, so only whole "key":value pairs match.
func agyFinishHooks(file string) map[string]any {
	stop := `i=$(cat); c=${i#*'"conversationId":"'}; c=${c%%'"'*}; ` +
		`case "$i" in *'"terminationReason":"ERROR"'*) ;; *'"fullyIdle":true'*) ` +
		`case "$i" in *'"rootConversationId":"'"$c"'"'*) ` + writeFinishFile(file) + `;; esac;; esac; echo '{}'`
	// agy fails a hook that doesn't print JSON.
	resume := []map[string]string{{"type": "command", "command": "rm -f " + file + "; echo '{}'"}}
	return map[string]any{
		"Stop":          []map[string]string{{"type": "command", "command": stop}},
		"PreInvocation": resume,
		"PreToolUse":    []map[string]any{{"matcher": "*", "hooks": resume}},
	}
}

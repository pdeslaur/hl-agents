// Package harness builds the command line of the agent CLI that an image runs, so the rest of hl-agents
// stays the same for every CLI.
package harness

import "fmt"

// Claude is Claude Code, the CLI an agent runs when it doesn't name one.
const Claude = "claude"

// Options are what hl-agentd asks of a run besides its command and prompt. The zero value asks for nothing.
type Options struct {
	// Model is the model the run uses, the CLI's default when it's empty.
	Model string
	// UsagePlan is the subscription whose usage the run reports to usage.GuestDir, none when it's empty.
	UsagePlan string
	// MCPServers are the MCP servers the run gets.
	MCPServers []MCPServer
	// FinishFile is a guest path that the CLI creates when it has nothing left to do, and removes when it
	// starts working again. It reports nothing when it's empty. See runner.FinishGuestFile.
	FinishFile string
}

// MCPServer is an MCP server that the CLI starts in the guest and talks to over stdio.
type MCPServer struct {
	Name string
	// Command is the server's program and its arguments.
	Command []string
	// Tools are the tools the agent can call without asking for permission.
	Tools []string
	// Instructions tell the agent when to use the tools. They're added to its prompt.
	Instructions string
	// EndsSession are the tools that end the run once they succeed. agy can't do that, so Instructions must
	// also tell the agent to stop.
	EndsSession []string
}

// CLI is one agent CLI.
type CLI interface {
	// Check rejects options that the CLI can't honor with command, so nothing is left out silently.
	Check(command []string, o Options) error
	// Command returns command, then prompt when it isn't empty, then whatever o asks for.
	// It checks o first, and fails when the CLI needs a prompt and prompt is empty.
	Command(command []string, prompt string, o Options) ([]string, error)
	// TranscriptPath is where the CLI writes its transcripts in the guest by default.
	TranscriptPath() string
	// Conversations returns the guest folder that the CLI resumes from, and the glob pattern of a conversation in it.
	// When the folder is TranscriptPath, whatever is mounted for the transcripts holds the conversations too.
	Conversations() (dir, pattern string)
	// SkillsPath is the guest folder with one folder per skill, empty when the CLI can't be given skills.
	SkillsPath() string
	// GuestFiles returns the read-only files that a run of command with o needs, by absolute guest path.
	GuestFiles(command []string, o Options) (map[string][]byte, error)
}

// Lookup returns the CLI named name, Claude Code when it's empty.
func Lookup(name string) (CLI, error) {
	switch name {
	case "", Claude:
		return claudeCode{}, nil
	case Agy:
		return agy{}, nil
	}
	return nil, fmt.Errorf("unknown cli %q", name)
}

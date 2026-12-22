// Package harness builds the command line of the agent CLI that an image
// runs. Each CLI hl-agentd knows has one type here, which says what it
// supports and how to ask for it, so the rest of hl-agents stays the same for
// every CLI.
package harness

import "fmt"

// Claude is Claude Code, the CLI an agent runs when it doesn't name one.
const Claude = "claude"

// Options are what hl-agentd asks of a run, besides its command and prompt.
// The zero value asks for nothing.
type Options struct {
	// Model is the model the run uses, the CLI's default when it's empty.
	Model string
	// UsagePlan names the subscription whose usage the run reports to
	// usage.GuestDir, none when it's empty.
	UsagePlan string
	// Questions gives the run the question.ToolName tool, served by
	// question.ToolBinary in the guest, and adds question.Instructions to its
	// prompt.
	Questions bool
	// FinishFile is where the CLI reports that it's finished, in the guest:
	// it creates the file when it has nothing left to do, and removes it when
	// it starts working again. It reports nothing when it's empty. See
	// runner.FinishGuestFile.
	FinishFile string
}

// CLI is one agent CLI.
type CLI interface {
	// Check rejects options that the CLI can't honor with command. Nothing
	// that's asked for is ever left out silently.
	Check(command []string, o Options) error
	// Command returns the command line of a run: command, then prompt when
	// it isn't empty, then whatever o asks for. It checks o first, and fails
	// when the CLI needs a prompt and prompt is empty.
	Command(command []string, prompt string, o Options) ([]string, error)
	// TranscriptPath is where the CLI writes its session transcripts in the
	// guest by default.
	TranscriptPath() string
	// SkillsPath is the folder in the guest where the CLI reads personal
	// skills, one folder per skill holding its SKILL.md. It's empty when the
	// CLI can't be given skills.
	SkillsPath() string
	// GuestFiles returns read-only files the CLI needs in the guest for a run
	// with options o, keyed by their absolute guest path.
	GuestFiles(o Options) (map[string][]byte, error)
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

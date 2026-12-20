package fleet

import (
	"fmt"
	"strings"
)

// CLIClaude is Claude Code, the CLI an agent runs when it doesn't name one.
const CLIClaude = "claude"

// CLI builds the arguments that hl-agentd adds to the command of an agent
// running one program. Each program the fleet knows has its own CLI.
type CLI interface {
	// ModelArgs returns the arguments that make a run use model. They go
	// after the prompt, so the program must accept options there.
	ModelArgs(model string) []string
	// SetsModel reports whether command already chooses a model.
	SetsModel(command []string) bool
}

// LookupCLI returns the CLI named name, Claude Code when it's empty.
func LookupCLI(name string) (CLI, error) {
	switch name {
	case "", CLIClaude:
		return claudeCode{}, nil
	}
	return nil, fmt.Errorf("unknown cli %q", name)
}

// claudeCode takes --model with an alias such as opus, which follows the
// latest model of its family, or a full model name, which stays fixed.
type claudeCode struct{}

func (claudeCode) ModelArgs(model string) []string { return []string{"--model", model} }

func (claudeCode) SetsModel(command []string) bool { return hasFlag(command, "--model") }

// hasFlag reports whether args has flag, on its own or as flag=value.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// ModelArgs returns the arguments that make a run of a with command use its
// model, none when it has no model. It fails when a's CLI is unknown, or when
// command chooses a model too.
func (a Agent) ModelArgs(command []string) ([]string, error) {
	cli, err := LookupCLI(a.CLI)
	if err != nil {
		return nil, err
	}
	if a.Model == "" {
		return nil, nil
	}
	if strings.HasPrefix(a.Model, "-") {
		return nil, fmt.Errorf("model %q must not start with -", a.Model)
	}
	if cli.SetsModel(command) {
		return nil, fmt.Errorf("model is set, so the command must not choose one with --model")
	}
	return cli.ModelArgs(a.Model), nil
}

// CheckModel rejects a model that hl-agentd can't pass to a's CLI, and a
// model that a's command also chooses.
func (a Agent) CheckModel() error {
	_, err := a.ModelArgs(a.Command)
	return err
}

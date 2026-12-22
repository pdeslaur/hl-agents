package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// chosenCLI is an entry of an agent's clis, set up for one run.
type chosenCLI struct {
	config  fleet.CLI
	cli     harness.CLI
	opts    harness.Options
	command []string
}

// chooseCLI returns the first entry of agent's clis that req can use and whose
// plan is under its usageLimit. Any error but a usage limit ends the search.
// When every plan is at its limit, the error wraps ErrUsageLimitReached and
// gives the reason for each.
func (s *Server) chooseCLI(ctx context.Context, req DispatchRequest, agent fleet.Agent) (chosenCLI, error) {
	entries, err := usableCLIs(req, agent)
	if err != nil {
		return chosenCLI{}, fmt.Errorf("%w: %w", errInvalidRequest, err)
	}
	var limits error
	for i, c := range entries {
		chosen, err := checkCLI(req, agent, c)
		if err != nil {
			if limits != nil {
				// Not wrapped, because this error isn't a usage limit.
				err = fmt.Errorf("%w (tried after: %v)", err, limits)
			}
			return chosenCLI{}, fmt.Errorf("%w: %w", errInvalidRequest, err)
		}
		chosen.opts.Model, err = s.checkUsage(ctx, req.Agent, c, chosen.command)
		if err == nil {
			return chosen, nil
		}
		if !errors.Is(err, ErrUsageLimitReached) {
			return chosenCLI{}, fmt.Errorf("agent %q: %w", req.Agent, err)
		}
		if i < len(entries)-1 {
			clog.FromContext(ctx).Info("trying the agent's next CLI", "agent", req.Agent, "cli", c.Name(), "reason", err)
		}
		if limits == nil {
			limits = err
		} else {
			limits = fmt.Errorf("%w; %w", limits, err)
		}
	}
	return chosenCLI{}, fmt.Errorf("agent %q: %w", req.Agent, limits)
}

// usableCLIs returns the entries of agent's clis that req can use, in order.
func usableCLIs(req DispatchRequest, agent fleet.Agent) ([]fleet.CLI, error) {
	if len(agent.CLIs) == 0 {
		return nil, fmt.Errorf("agent %q has no clis", req.Agent)
	}
	is := req.interactive
	if is != nil && is.CLI != "" {
		same := slices.DeleteFunc(slices.Clone(agent.CLIs), func(c fleet.CLI) bool { return c.Name() != is.CLI })
		if len(same) == 0 {
			return nil, fmt.Errorf("session %q started with %s, which agent %q no longer has in its clis", is.Label, is.CLI, req.Agent)
		}
		return same, nil
	}
	savedWithoutCLI := is != nil && is.TranscriptDir != ""
	// A command is written for one CLI.
	if savedWithoutCLI || len(req.Command) > 0 {
		return agent.CLIs[:1], nil
	}
	return agent.CLIs, nil
}

// checkCLI sets up c for req, and fails when it can't do what req or agent asks.
func checkCLI(req DispatchRequest, agent fleet.Agent, c fleet.CLI) (chosenCLI, error) {
	if req.interactive != nil {
		if err := checkInteractive(req.Agent, c); err != nil {
			return chosenCLI{}, err
		}
	}
	command := c.Command
	if len(req.Command) > 0 {
		command = req.Command
	}
	cli, opts, err := agent.Harness(c)
	if err == nil {
		err = cli.Check(command, opts)
	}
	if err != nil {
		return chosenCLI{}, fmt.Errorf("agent %q: %w", req.Agent, err)
	}
	return chosenCLI{config: c, cli: cli, opts: opts, command: command}, nil
}

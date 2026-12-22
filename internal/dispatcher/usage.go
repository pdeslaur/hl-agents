package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// ErrUsageLimitReached is returned when an agent's plan is used beyond its usageLimit.
var ErrUsageLimitReached = errors.New("usage limit reached")

// checkUsage returns ErrUsageLimitReached when agent's plan is used beyond its
// usageLimit. Usage only goes up within a window, so an old report still counts:
// it's compared with what the window allows now, which grows as its reset gets
// closer. A report that can't be read doesn't block, because only a new run can
// replace it. The Google plan's report is taken right before the run, by
// checkGoogleUsage, and a check that fails doesn't block either.
func (s *Server) checkUsage(ctx context.Context, name string, agent fleet.Agent, command []string) error {
	limit := agent.UsageLimit
	if limit == nil {
		return nil
	}
	var windows []usage.Window
	var err error
	if limit.Plan == usage.PlanGoogle {
		windows, err = s.checkGoogleUsage(ctx, name, agent, command)
	} else {
		windows, err = usage.Read(usage.Dir(s.Config.StateDir, limit.Plan), time.Now())
	}
	if err != nil {
		clog.FromContext(ctx).Warn("ignoring usage report", "agent", name, "plan", limit.Plan, "err", err)
		return nil
	}
	now := time.Now()
	for _, w := range windows {
		if allowed := w.Allowed(limit.MaxPercent, now); w.UsedPercent >= allowed {
			return fmt.Errorf("%w: %s plan has used %.0f%% of its %s limit, %.0f%% allowed until it resets at %s (maxPercent %d)",
				ErrUsageLimitReached, limit.Plan, w.UsedPercent, w.Name, allowed, w.ResetsAt.Format(time.RFC3339), limit.MaxPercent)
		}
	}
	return nil
}

// usageCheckTimeout bounds the microVM that checks the Google plan's usage.
const usageCheckTimeout = 2 * time.Minute

// usageCheckLabel is the label a usage check is saved and its container named
// with.
const usageCheckLabel = "usage"

// checkGoogleUsage starts a microVM with agent's image and sign-in token that
// only runs agy usage --json, with command's program as agy, and returns the
// windows of its report that apply to agent's model. The microVM gets no
// workspace, prompt or GitHub token, and its report a folder of its own.
func (s *Server) checkGoogleUsage(ctx context.Context, name string, agent fleet.Agent, command []string) ([]usage.Window, error) {
	if s.Config.StateDir == "" {
		return nil, errors.New("the fleet has no state directory to check usage in")
	}
	if len(command) == 0 {
		return nil, errors.New("the agent has no command to check usage with")
	}
	root := usage.Dir(s.Config.StateDir, usage.PlanGoogle)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, err
	}
	now := time.Now()
	container := transcript.ContainerName(name, transcript.NewRun("", name, usageCheckLabel, now))
	saved, err := s.saveNewRun(savedRun{Agent: name, Label: usageCheckLabel, ContainerName: container, StartedAt: now.UTC()})
	if err != nil {
		return nil, err
	}
	defer s.runOver(ctx, saved)
	dir, err := os.MkdirTemp(root, name+"-")
	if err != nil {
		return nil, err
	}
	defer s.removeRunFolder(ctx, dir)
	saved.Folders = []string{dir}
	if err := s.saveRun(saved); err != nil {
		return nil, err
	}

	program := harness.Agy
	if !strings.HasPrefix(command[0], "-") {
		program = command[0]
	}

	var mounts []runner.Mount
	if oauth := oauthMount(agent); oauth != nil {
		mounts = append(mounts, *oauth)
	}
	mounts = append(mounts, runner.Mount{
		Name:      "usage folder",
		HostPath:  dir,
		GuestPath: usage.GuestDir,
		Relabel:   runner.RelabelShared,
	})

	ctx, cancel := context.WithTimeout(ctx, usageCheckTimeout)
	defer cancel()
	res, err := s.Runner.Run(ctx, runner.RunRequest{
		Label:           fmt.Sprintf("%s-usage-%d", name, time.Now().UnixNano()),
		Image:           agent.Image,
		ClearEntrypoint: true,
		Command:         usage.GoogleCommand(program),
		Network:         s.Config.Network,
		ProxyURL:        s.proxyURL(name),
		TTL:             usageCheckTimeout,
		Mounts:          mounts,
		ContainerName:   container,
		OnStart: func(sessionID, _ string) {
			saved.SessionID = sessionID
			if err := s.saveRun(saved); err != nil {
				clog.FromContext(ctx).Error("save usage check failed, a restart won't close its session", "agent", name, "session", sessionID, "err", err)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("usage check: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("usage check exited %d", res.ExitCode)
	}
	return usage.ReadGoogle(dir, agent.Model, time.Now())
}

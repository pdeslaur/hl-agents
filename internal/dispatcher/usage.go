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
// usageLimit, and otherwise the model to run, which is agent's unless that's a
// short agy name. Usage only goes up within a window, so an old report still
// counts: it's compared with what the window allows now, which grows as its
// reset gets closer. A report that can't be read doesn't block, because only a
// new run can replace it. The Google plan's report is taken right before the
// run, by checkGoogle, and a check that fails doesn't block either.
func (s *Server) checkUsage(ctx context.Context, name string, agent fleet.Agent, command []string) (string, error) {
	limit := agent.UsageLimit
	google := limit != nil && limit.Plan == usage.PlanGoogle
	short := agent.CLI == harness.Agy && harness.IsShortAgyModel(agent.Model)
	model := agent.Model
	var windows []usage.Window
	var err error
	if google || short {
		var dir string
		dir, err = s.checkGoogle(ctx, name, agent, command, short, google)
		defer s.removeRunFolder(ctx, dir)
		if short {
			var noMatch error
			if model, noMatch = resolveModel(ctx, name, model, dir, err); noMatch != nil {
				return "", fmt.Errorf("%w: %w", errInvalidRequest, noMatch)
			}
		}
		if google && err == nil {
			windows, err = usage.ReadGoogle(dir, model, time.Now())
		}
	} else if limit != nil {
		windows, err = usage.Read(usage.Dir(s.Config.StateDir, limit.Plan), time.Now())
	}
	if limit == nil {
		return model, nil
	}
	if err != nil {
		clog.FromContext(ctx).Warn("ignoring usage report", "agent", name, "plan", limit.Plan, "err", err)
		return model, nil
	}
	now := time.Now()
	for _, w := range windows {
		if allowed := w.Allowed(limit.MaxPercent, now); w.UsedPercent >= allowed {
			return "", fmt.Errorf("%w: %s plan has used %.0f%% of its %s limit, %.0f%% allowed until it resets at %s (maxPercent %d)",
				ErrUsageLimitReached, limit.Plan, w.UsedPercent, w.Name, allowed, w.ResetsAt.Format(time.RFC3339), limit.MaxPercent)
		}
	}
	return model, nil
}

// resolveModel returns the model that the short name model stands for among
// those that checkGoogle saved in dir, and fails when none matches. When the
// models couldn't be listed, it returns model as it is: it may be an exact ID,
// and agy rejects a name it doesn't know. checkErr is how the check failed, nil
// if it didn't.
func resolveModel(ctx context.Context, name, model, dir string, checkErr error) (string, error) {
	log := clog.FromContext(ctx)
	// dir can hold the models even when the check failed after listing them.
	list, err := "", checkErr
	if dir != "" {
		list, err = usage.ReadModels(dir)
	}
	if err != nil {
		if checkErr != nil {
			err = checkErr
		}
		log.Warn("can't list agy's models, passing the model as it is", "agent", name, "model", model, "err", err)
		return model, nil
	}
	resolved, err := harness.ResolveAgyModel(model, list)
	if err != nil {
		return "", err
	}
	log.Info("chose agy model", "agent", name, "model", model, "resolved", resolved)
	return resolved, nil
}

// usageCheckTimeout bounds the microVM that checks agy's usage and models.
const usageCheckTimeout = 2 * time.Minute

// usageCheckLabel is the label a usage check is saved and its container named
// with.
const usageCheckLabel = "usage"

// checkGoogle starts a microVM with agent's image and sign-in token that only
// runs agy models when models is set, and agy usage --json when report is, with
// command's program as agy. It returns the folder with their output, which the
// caller removes: it can hold some even when the check fails, and is empty when
// there's no folder. The microVM gets no workspace, prompt or GitHub token.
func (s *Server) checkGoogle(ctx context.Context, name string, agent fleet.Agent, command []string, models, report bool) (string, error) {
	if s.Config.StateDir == "" {
		return "", errors.New("the fleet has no state directory to check usage or models in")
	}
	if len(command) == 0 {
		return "", errors.New("the agent has no command to check usage or models with")
	}
	root := usage.Dir(s.Config.StateDir, usage.PlanGoogle)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return "", err
	}
	now := time.Now()
	container := transcript.ContainerName(name, transcript.NewRun("", name, usageCheckLabel, now))
	saved, err := s.saveNewRun(savedRun{Agent: name, Label: usageCheckLabel, ContainerName: container, StartedAt: now.UTC()})
	if err != nil {
		return "", err
	}
	defer s.runOver(ctx, saved)
	dir, err := os.MkdirTemp(root, name+"-")
	if err != nil {
		return "", err
	}
	saved.Folders = []string{dir}
	if err := s.saveRun(saved); err != nil {
		return dir, err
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
		Command:         usage.GoogleCommand(program, models, report),
		Network:         s.Config.Network,
		ProxyURL:        s.proxyURL(name),
		TTL:             usageCheckTimeout,
		Mounts:          mounts,
		ContainerName:   container,
		OnStart: func(sessionID, _ string) {
			saved.SessionID, saved.EndsAt = sessionID, time.Now().UTC().Add(usageCheckTimeout)
			if err := s.saveRun(saved); err != nil {
				clog.FromContext(ctx).Error("save usage check failed, a restart won't close its session", "agent", name, "session", sessionID, "err", err)
			}
		},
	})
	saved.setEnded(res)
	if err != nil {
		return dir, fmt.Errorf("agy check: %w", err)
	}
	if res.ExitCode != 0 {
		return dir, fmt.Errorf("agy check exited %d", res.ExitCode)
	}
	return dir, nil
}

package dispatcher

import (
	"context"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"
)

// schedules runs agents at their intervals, one scheduled run at a time per
// agent. The zero value has none: set isRunning and run before update.
type schedules struct {
	// isRunning reports whether agent has a run going, scheduled or not.
	isRunning func(agent string) bool
	// run does one scheduled run of agent and returns once it's over.
	run func(ctx context.Context, agent string)

	mu    sync.Mutex
	loops map[string]scheduleLoop
	// sweeping has the agents whose scheduled run is going. An agent's old loop
	// can still be in its run when the new one ticks, so they share it.
	sweeping map[string]bool
}

type scheduleLoop struct {
	interval time.Duration
	cancel   context.CancelFunc
}

// update makes intervals, by agent, the only schedules. It doesn't interrupt
// runs: only ctx, which has to be the same in every call, cancels them.
func (s *schedules) update(ctx context.Context, intervals map[string]time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loops == nil {
		s.loops = map[string]scheduleLoop{}
	}

	for agent, loop := range s.loops {
		if want, ok := intervals[agent]; !ok || want != loop.interval {
			loop.cancel()
			delete(s.loops, agent)
			clog.FromContext(ctx).Info("scheduled agent stopped", "agent", agent)
		}
	}

	for agent, interval := range intervals {
		if _, ok := s.loops[agent]; ok {
			continue
		}
		loopCtx, cancel := context.WithCancel(ctx)
		s.loops[agent] = scheduleLoop{interval: interval, cancel: cancel}
		go s.loop(loopCtx, ctx, agent, interval)
	}
}

func (s *schedules) loop(loopCtx, runCtx context.Context, agent string, interval time.Duration) {
	log := clog.FromContext(loopCtx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	log.Info("scheduled agent enabled", "agent", agent, "interval", interval.String())
	for {
		select {
		case <-loopCtx.Done():
			return
		case <-ticker.C:
			if loopCtx.Err() != nil {
				return
			}
			if !s.begin(agent) {
				log.Info("skipping scheduled run: agent already running", "agent", agent)
				continue
			}
			func() {
				defer s.end(agent)
				s.run(runCtx, agent)
			}()
			if loopCtx.Err() != nil {
				return
			}
			// The ticker keeps one tick pending while the run is in progress, so a
			// run longer than the interval would otherwise start another sweep
			// right away. Reset drops that tick and waits a full interval.
			ticker.Reset(interval)
		}
	}
}

// begin reports whether a scheduled run of agent can start. If so, no other
// can until end.
func (s *schedules) begin(agent string) bool {
	if !s.claim(agent) {
		return false
	}
	// Only after the claim, or another loop could start a run in between.
	if s.isRunning(agent) {
		s.end(agent)
		return false
	}
	return true
}

func (s *schedules) claim(agent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sweeping[agent] {
		return false
	}
	if s.sweeping == nil {
		s.sweeping = map[string]bool{}
	}
	s.sweeping[agent] = true
	return true
}

func (s *schedules) end(agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sweeping, agent)
}

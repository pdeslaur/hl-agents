package dispatcher

import (
	"context"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// Pause is set on an agent whose runs failed before it could start working,
// usually because of a setup problem such as a broken sign-in. Schedules
// don't start the agent until it's over.
type Pause struct {
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
	// Failures counts the runs in a row that failed this way.
	Failures int `json:"failures"`
}

const (
	// firstPause is how long the first failure pauses an agent. Each failure
	// in a row doubles it, up to maxPause.
	firstPause = 10 * time.Minute
	maxPause   = 2 * time.Hour
)

// pauseFor returns how long an agent is paused after failures setup failures
// in a row.
func pauseFor(failures int) time.Duration {
	d := firstPause
	for i := 1; i < failures && d < maxPause; i++ {
		d *= 2
	}
	return min(d, maxPause)
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// setupFailed ends p as failed when its agent never started working. The run
// doesn't use an attempt on its work item, but it still counts towards
// dailyCap, and the agent is paused.
func (s *Server) setupFailed(ctx context.Context, p *preparedRun, exitCode int, err error) {
	// A run that has a saved file isn't over while hl-agentd is stopping: its
	// next start cleans up.
	if p.saved == nil || !s.stopping() {
		s.afterRun(ctx, p, reconcile.End{Result: reconcile.NotStarted, ExitCode: exitCode})
	}
	s.finish(ctx, p, "failed", exitCode, err)
	log := clog.FromContext(ctx)
	if s.Quotas != nil && p.attemptKey != "" {
		if err := s.Quotas.GiveBack(p.attemptKey, p.attemptDay); err != nil {
			log.Warn("give back attempt failed", "agent", p.record.Agent, "label", p.label, "err", err)
		}
	}

	s.mu.Lock()
	if s.pauses == nil {
		s.pauses = map[string]Pause{}
	}
	pause := s.pauses[p.record.Agent]
	pause.Failures++
	pause.Until = s.clock().Add(pauseFor(pause.Failures)).UTC()
	pause.Reason = p.label + ": " + err.Error()
	s.pauses[p.record.Agent] = pause
	s.mu.Unlock()

	log.Warn("agent paused: run failed before the agent started", "agent", p.record.Agent, "label", p.label,
		"until", pause.Until.Format(time.RFC3339), "failures", pause.Failures, "err", err, "cli", p.record.CLI)
}

// started clears agent's pause, since one of its runs got to start.
func (s *Server) started(agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pauses, agent)
}

// pausedLocked returns agent's pause, if it isn't over.
func (s *Server) pausedLocked(agent string) (Pause, bool) {
	pause, ok := s.pauses[agent]
	if !ok || !s.clock().Before(pause.Until) {
		return Pause{}, false
	}
	return pause, true
}

func (s *Server) paused(agent string) (Pause, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pausedLocked(agent)
}

package dispatcher

import (
	"context"
	"sync"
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

// pauses knows which agents wait after a run that never started. The zero value
// has none and is ready to use.
type pauses struct {
	mu sync.Mutex
	// byAgent keeps a pause that's over, so that the next failure doubles it.
	byAgent map[string]Pause
}

// fail pauses agent from now, for longer after each failure in a row.
func (p *pauses) fail(agent, reason string, now time.Time) Pause {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byAgent == nil {
		p.byAgent = map[string]Pause{}
	}
	pause := p.byAgent[agent]
	pause.Failures++
	pause.Until = now.Add(pauseFor(pause.Failures)).UTC()
	pause.Reason = reason
	p.byAgent[agent] = pause
	return pause
}

// clear ends agent's pause and forgets its failures. It reports whether there
// were any.
func (p *pauses) clear(agent string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.byAgent[agent]
	delete(p.byAgent, agent)
	return ok
}

// current returns agent's pause, if it isn't over at now.
func (p *pauses) current(agent string, now time.Time) (Pause, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pause, ok := p.byAgent[agent]
	if !ok || !now.Before(pause.Until) {
		return Pause{}, false
	}
	return pause, true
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

	pause := s.pauses.fail(p.record.Agent, p.label+": "+err.Error(), s.clock())
	log.Warn("agent paused: run failed before the agent started", "agent", p.record.Agent, "label", p.label,
		"until", pause.Until.Format(time.RFC3339), "failures", pause.Failures, "err", err, "cli", p.record.CLI)
}

func (s *Server) paused(agent string) (Pause, bool) {
	return s.pauses.current(agent, s.clock())
}

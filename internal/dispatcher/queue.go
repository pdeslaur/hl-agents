package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	// busyRetry is when to try again while another run is in the way. Nothing
	// tells the queue that it ended.
	busyRetry = time.Minute
	// answerRetry is when to try again after an answered issue couldn't be
	// looked up.
	answerRetry = 10 * time.Minute
)

// RunQueue runs agents on the items in q until ctx ends, one at a time per
// agent. An item with a priority above 0, such as an issue whose question was
// just answered, doesn't wait for the agent's schedule. Call it after
// RestoreRuns.
func (s *Server) RunQueue(ctx context.Context, q *workqueue.Queue) {
	s.mu.Lock()
	s.pace.update(s.intervalsLocked(ctx), s.clock())
	s.mu.Unlock()
	q.Run(ctx, 1, s.runQueued)
}

// runQueued runs an agent on the item that key names, postpones the item, or
// returns nil to drop it.
func (s *Server) runQueued(ctx context.Context, key workqueue.WorkKey, priority int) error {
	routine := priority <= 0
	p, err := s.prepareQueued(ctx, key, routine)
	if p == nil || err != nil {
		return err
	}
	s.execute(ctx, p)
	if routine {
		s.pace.routineRunEnded(key.Agent, s.clock())
	}
	if ctx.Err() != nil {
		// hl-agentd is stopping: the run isn't over.
		return ctx.Err()
	}
	logCompleted(ctx, "queued run completed", s.runs.copyOf(p.record))
	// A run that started would have cleared the pause.
	if pause, ok := s.paused(key.Agent); ok {
		return postpone("agent paused: "+pause.Reason, pause.Until.Sub(s.clock()))
	}
	return nil
}

// prepareQueued prepares a run on the item that key names, or returns nil when
// the item needs no work.
func (s *Server) prepareQueued(ctx context.Context, key workqueue.WorkKey, routine bool) (*preparedRun, error) {
	log := clog.FromContext(ctx).With("agent", key.Agent, "key", key.Key)
	unlock, err := s.lookups.lock(ctx, key.Agent)
	if err != nil {
		return nil, err
	}
	defer unlock()

	agent, ok := s.agentConfig(key.Agent)
	if !ok || agent.Trigger == nil {
		log.Info("dropping queued work: the agent is gone or has no trigger")
		return nil, nil
	}
	pacing, ok := s.pace.of(key.Agent, key.Key)
	if !ok {
		log.Info("dropping queued work: the agent has no schedule")
		return nil, nil
	}
	_, label, err := reconcile.ParseItemKey(key.Key)
	if err != nil {
		return nil, err
	}
	// Before the lookup, so that waiting costs no GitHub calls.
	if err := s.cantStart(key.Agent, agent, label, pacing, routine); err != nil {
		return nil, err
	}

	item, err := s.lookUp(ctx, key, agent)
	switch {
	case errors.Is(err, reconcile.ErrNotAKey), err != nil && ctx.Err() != nil:
		return nil, err
	case err != nil:
		retry := pacing.interval
		if !routine {
			retry = min(retry, answerRetry)
		}
		return nil, postpone(err.Error(), retry)
	case item == nil:
		log.Info("dropping queued work: nothing to do")
		return nil, nil
	}
	// After the lookup, because an answer resets them.
	if s.attemptsUsed(ctx, key.Agent, agent, item.Repo, item.Label) {
		return nil, postpone("daily attempts used", untilNextDay(s.clock()))
	}

	req, err := itemRequest(key.Agent, agent, item)
	if err != nil {
		return nil, postpone(err.Error(), pacing.interval)
	}
	p, err := s.prepare(ctx, req)
	switch {
	case err == nil:
		return p, nil
	case ctx.Err() != nil:
		return nil, err
	case errors.Is(err, ErrQuotaExceeded):
		return nil, postpone(err.Error(), untilNextDay(s.clock()))
	case errors.Is(err, ErrUsageLimitReached):
		// Not until the plan's reset: the limit rises before it.
		s.pace.usageRefused(key.Agent, s.clock())
	}
	return nil, postpone(err.Error(), pacing.interval)
}

// cantStart returns an error that postpones the item with label when its agent
// can't start on it now, and nil when it can.
func (s *Server) cantStart(name string, agent fleet.Agent, label string, pacing pacing, routine bool) error {
	now := s.clock()
	if pause, ok := s.paused(name); ok {
		return postpone("agent paused: "+pause.Reason, pause.Until.Sub(now))
	}
	if s.Quotas != nil && agent.DailyCap > 0 && s.Quotas.Counts()[name] >= agent.DailyCap {
		return postpone(ErrQuotaExceeded.Error(), untilNextDay(now))
	}
	if now.Before(pacing.usageAt) {
		return postpone(ErrUsageLimitReached.Error(), pacing.usageAt.Sub(now))
	}
	if routine && now.Before(pacing.routineAt) {
		return postpone("schedule isn't due", pacing.routineAt.Sub(now))
	}
	if s.runs.isRunning(name) {
		return postpone("agent already running", busyRetry)
	}
	if s.held(name, label) {
		return postpone("an interrupted run may still be working on it", busyRetry)
	}
	return nil
}

// lookUp returns the item that key names, or nil when it needs no work. Only
// call it with the agent's lookups lock and while the agent isn't running, or a
// question that a run is posting could be posted twice.
func (s *Server) lookUp(ctx context.Context, key workqueue.WorkKey, agent fleet.Agent) (*reconcile.WorkItem, error) {
	src, err := s.triggerSource(key.Agent, agent)
	if err != nil {
		return nil, err
	}
	r, ok := src.(interface {
		Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver
	})
	if !ok {
		return nil, fmt.Errorf("the trigger of agent %q can't look up queued work", key.Agent)
	}
	s.pace.lookedUp(key.Agent, key.Key, s.clock())
	return r.Resolver(agent.Repos, s.tokenFor(agent)).Resolve(ctx, key.Key)
}

func postpone(reason string, d time.Duration) error {
	return fmt.Errorf("%s: %w", reason, workqueue.RequeueAfter(d))
}

// untilNextDay returns how long until midnight UTC, when the daily counts reset.
func untilNextDay(now time.Time) time.Duration {
	return now.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
}

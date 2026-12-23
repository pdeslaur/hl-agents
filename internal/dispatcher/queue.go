package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/discovery"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	// busyRetry is when to try again while another run is in the way. Nothing tells the queue that it ended.
	busyRetry = time.Minute
	// answerRetry is when to try again after an answered issue couldn't be looked up.
	answerRetry = 10 * time.Minute
	// urgent is the priority of an item that doesn't wait for the schedule, such as an issue that was just answered.
	urgent = 1
)

// RunQueue finds work for the agents with a reconciler, and runs them on it until ctx ends, one at a time per agent. It
// polls GitHub once per pollInterval, and keeps the work in q. Call it once, after RestoreRuns.
func (s *Server) RunQueue(ctx context.Context, q *workqueue.Queue, pollInterval time.Duration) {
	router := discovery.NewRouter(q)
	s.mu.Lock()
	s.queue, s.router = q, router
	intervals := s.intervalsLocked(ctx)
	s.pace.update(intervals, s.clock())
	s.updateQueueLocked(ctx, intervals)
	s.mu.Unlock()

	var finders sync.WaitGroup
	defer finders.Wait()
	if identity := s.observerIdentity(); identity != "" {
		poller := discovery.NewPoller(router, s.sharedTriggers().client, s.GitHubAuth, identity)
		finders.Go(func() { poller.Run(ctx, pollInterval) })
	}
	finders.Go(func() { s.followUpAll(ctx, pollInterval) })
	q.Run(ctx, 1, func(ctx context.Context, key workqueue.WorkKey, priority int) error {
		return s.runQueued(ctx, key, priority, pollInterval)
	})
}

// updateQueueLocked also checks the work that waits again: what it waits for may have changed.
func (s *Server) updateQueueLocked(ctx context.Context, intervals map[string]time.Duration) {
	if s.observerIdentity() == "" {
		for _, name := range slices.Sorted(maps.Keys(s.Config.Agents)) {
			if s.Config.Agents[name].Reconciler != nil {
				clog.FromContext(ctx).Error("not looking for work: the agent has a reconciler, but the fleet has no sources.github.observerIdentity", "agent", name)
			}
		}
	}
	agents := maps.Clone(s.Config.Agents)
	maps.DeleteFunc(agents, func(name string, _ fleet.Agent) bool { return intervals[name] == 0 })
	s.router.SetAgents(ctx, agents, func(name string, agent fleet.Agent) (reconcile.Matcher, error) {
		src, err := s.triggerSource(name, agent)
		if err != nil {
			return nil, err
		}
		m, ok := src.(reconcile.Matcher)
		if !ok {
			return nil, fmt.Errorf("the reconciler of agent %q can't select work from lists", name)
		}
		return m, nil
	})
	s.queue.MakeReady()
}

func (s *Server) observerIdentity() string {
	if s.Config.Sources == nil || s.Config.Sources.GitHub == nil {
		return ""
	}
	return s.Config.Sources.GitHub.ObserverIdentity
}

func (s *Server) retryQueued() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queue != nil {
		s.queue.MakeReady()
	}
}

// followUpAll does the FollowUp of idle agents now and then once per interval, until ctx ends.
func (s *Server) followUpAll(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		names := slices.Sorted(maps.Keys(s.Config.Agents))
		s.mu.Unlock()
		for _, name := range names {
			s.followUpIdle(ctx, name)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) followUpIdle(ctx context.Context, name string) {
	unlock, err := s.lookups.lock(ctx, name)
	if err != nil {
		return
	}
	defer unlock()
	agent, ok := s.agentConfig(name)
	_, scheduled := s.pace.of(name, "")
	if ok && agent.Reconciler != nil && scheduled && !s.runs.isRunning(name) {
		s.followUp(ctx, name, agent)
	}
}

// followUp reports whether the FollowUp of an agent's reconciler queued urgent work. The conditions of lookUp apply.
func (s *Server) followUp(ctx context.Context, name string, agent fleet.Agent) (found bool) {
	src, err := s.triggerSource(name, agent)
	if err != nil {
		// Logged when the config was loaded.
		return false
	}
	f, ok := src.(reconcile.FollowUp)
	if !ok {
		return false
	}
	s.pace.followedUp(name, s.clock())
	for _, key := range f.FollowUp(ctx) {
		if err := s.queue.Enqueue(workqueue.WorkKey{Agent: name, Source: discovery.Source, Key: key}, urgent); err != nil {
			clog.FromContext(ctx).Error("queue urgent work failed, a poll has to find it", "agent", name, "key", key, "err", err)
			continue
		}
		found = true
	}
	return found
}

// runQueued runs an agent on the item that key names, postpones the item, or returns nil to drop it. Before routine
// work, it does a FollowUp when the last is older than followUpEvery.
func (s *Server) runQueued(ctx context.Context, key workqueue.WorkKey, priority int, followUpEvery time.Duration) error {
	routine := priority < urgent
	p, err := s.prepareQueued(ctx, key, routine, followUpEvery)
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
		return postpone("agent paused: "+pause.Reason, pause.Until)
	}
	return nil
}

// prepareQueued prepares a run on the item that key names, or returns nil when the item needs no work.
func (s *Server) prepareQueued(ctx context.Context, key workqueue.WorkKey, routine bool, followUpEvery time.Duration) (*preparedRun, error) {
	log := clog.FromContext(ctx).With("agent", key.Agent, "key", key.Key)
	unlock, err := s.lookups.lock(ctx, key.Agent)
	if err != nil {
		return nil, err
	}
	defer unlock()

	agent, ok := s.agentConfig(key.Agent)
	if !ok || agent.Reconciler == nil {
		log.Info("dropping queued work: the agent is gone or has no reconciler")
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
	// The agent can be busy each time followUpAll comes by.
	if routine && s.clock().Sub(pacing.followedUp) >= followUpEvery && s.followUp(ctx, key.Agent, agent) {
		return nil, postpone("urgent work goes first", s.clock())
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
		return nil, postpone(err.Error(), s.clock().Add(retry))
	case item == nil:
		log.Info("dropping queued work: nothing to do")
		return nil, nil
	}
	// After the lookup, because an answer resets them.
	if s.attemptsUsed(ctx, key.Agent, agent, item.Repo, item.Label) {
		return nil, postpone("daily attempts used", nextDay(s.clock()))
	}

	req, err := itemRequest(key.Agent, agent, item)
	if err != nil {
		return nil, postpone(err.Error(), s.clock().Add(pacing.interval))
	}
	p, err := s.prepare(ctx, req)
	now := s.clock()
	switch {
	case err == nil:
		return p, nil
	case ctx.Err() != nil:
		return nil, err
	case errors.Is(err, ErrRateLimitReached):
		return nil, postpone(err.Error(), s.nextSlot(key.Agent, agent))
	case errors.Is(err, ErrUsageLimitReached):
		// Not until the plan's reset: the limit rises before it.
		s.pace.usageRefused(key.Agent, now)
	}
	return nil, postpone(err.Error(), now.Add(pacing.interval))
}

// cantStart returns an error that postpones the item with label when its agent can't start on it now.
func (s *Server) cantStart(name string, agent fleet.Agent, label string, pacing pacing, routine bool) error {
	now := s.clock()
	if pause, ok := s.paused(name); ok {
		return postpone("agent paused: "+pause.Reason, pause.Until)
	}
	if next := s.nextSlot(name, agent); !next.IsZero() {
		return postpone(ErrRateLimitReached.Error(), next)
	}
	if now.Before(pacing.usageAt) {
		return postpone(ErrUsageLimitReached.Error(), pacing.usageAt)
	}
	if routine && now.Before(pacing.routineAt) {
		return postpone("schedule isn't due", pacing.routineAt)
	}
	// Whole minutes, so that all of the agent's items are ready at once and the first in line goes.
	retry := now.Truncate(busyRetry).Add(busyRetry)
	if s.runs.isRunning(name) {
		return postpone("agent already running", retry)
	}
	if s.held(name, label) {
		return postpone("an interrupted run may still be working on it", retry)
	}
	return nil
}

// nextSlot returns when the agent's rateLimits have room for a run, or the zero time when they do now.
func (s *Server) nextSlot(name string, agent fleet.Agent) time.Time {
	if s.Quotas == nil {
		return time.Time{}
	}
	windows, err := agent.RateWindows()
	if err != nil {
		// prepare refuses the run and says why.
		return time.Time{}
	}
	return s.Quotas.NextSlot(name, windows)
}

// lookUp returns the item that key names, or nil when it needs no work. Only call it with the agent's lookups lock and
// while the agent isn't running, or a question that a run is posting could be posted twice.
func (s *Server) lookUp(ctx context.Context, key workqueue.WorkKey, agent fleet.Agent) (*reconcile.WorkItem, error) {
	src, err := s.triggerSource(key.Agent, agent)
	if err != nil {
		return nil, err
	}
	r, ok := src.(interface {
		Resolver(repos []string, tokenFor reconcile.TokenFunc) reconcile.Resolver
	})
	if !ok {
		return nil, fmt.Errorf("the reconciler of agent %q can't look up queued work", key.Agent)
	}
	s.pace.lookedUp(key.Agent, key.Key, s.clock())
	return r.Resolver(agent.Repos, s.tokenFor(agent)).Resolve(ctx, key.Key)
}

func postpone(reason string, until time.Time) error {
	return fmt.Errorf("%s: %w", reason, workqueue.RequeueAt(until))
}

// nextDay returns the next midnight UTC, when the daily attempts reset.
func nextDay(now time.Time) time.Time {
	return now.Truncate(24 * time.Hour).Add(24 * time.Hour)
}

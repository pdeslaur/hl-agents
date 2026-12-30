package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/discovery"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	// busyRetry is when to try again while another run is in the way. Nothing tells the queue that it ended.
	busyRetry = time.Minute
	// failedRetry is when to try again after a failed lookup or preparation, or a full usageLimit.
	failedRetry = 10 * time.Minute
	// followUpInterval is the longest time between two FollowUps of an agent that isn't busy.
	followUpInterval = 2 * time.Minute
	// notReadyRetry is when to look up an item again that wasn't ready.
	notReadyRetry = 2 * time.Minute
	// lookupInterval is the shortest time between two routine lookups of one item, and between two FollowUps of an
	// agent.
	lookupInterval = 30 * time.Second
	// urgent is the priority of an item that goes before all other work, such as an issue that was just answered.
	urgent = discovery.EventPriority + 1
)

// RunQueue finds work for the agents with a reconciler, and runs them on it until ctx ends, up to MaxRuns at once per
// agent. It polls GitHub once per pollInterval, reads what EventHandler accepts, and keeps the work in q. A pollInterval
// that's shorter than the queue's own delays between requests to GitHub shortens them too. Call it once, after
// RestoreRuns.
func (s *Server) RunQueue(ctx context.Context, q *workqueue.Queue, pollInterval time.Duration) {
	router := discovery.NewRouter(q)
	var poller *discovery.Poller
	if identity := s.observerIdentity(); identity != "" {
		poller = discovery.NewPoller(router, s.sharedTriggers().client, s.GitHubAuth, identity)
	}
	s.mu.Lock()
	s.queue, s.router, s.poller = q, router, poller
	s.followUpWake = make(chan struct{}, 1)
	s.updateQueueLocked(ctx)
	s.mu.Unlock()

	var finders sync.WaitGroup
	defer finders.Wait()
	if poller != nil {
		finders.Go(func() { poller.Run(ctx, pollInterval) })
		finders.Go(func() { poller.RunChanges(ctx, min(lookupInterval, pollInterval)) })
	}
	finders.Go(func() { s.followUpAll(ctx, min(followUpInterval, pollInterval), min(lookupInterval, pollInterval)) })
	q.Run(ctx, func(ctx context.Context, key workqueue.WorkKey, priority int) error {
		return s.runQueued(ctx, key, priority, pollInterval)
	})
}

// updateQueueLocked also checks the work that waits again: what it waits for may have changed.
func (s *Server) updateQueueLocked(ctx context.Context) {
	if s.observerIdentity() == "" {
		for _, name := range slices.Sorted(maps.Keys(s.Config.Agents)) {
			if s.Config.Agents[name].Reconciler != nil {
				clog.FromContext(ctx).Error("not looking for work: the agent has a reconciler, but the fleet has no sources.github.observerIdentity", "agent", name)
			}
		}
	}
	s.router.SetAgents(ctx, s.Config.Agents, func(name string, agent fleet.Agent) (reconcile.Matcher, error) {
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
	limits := map[string]int{}
	for name, agent := range s.Config.Agents {
		limits[name] = agent.MaxRuns()
	}
	s.queue.SetLimits(limits)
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

// followUpAll does the FollowUp of agents that aren't busy now and then once per interval, until ctx ends. It does those
// that are due in between, but not within dueInterval of the agent's last one.
func (s *Server) followUpAll(ctx context.Context, interval, dueInterval time.Duration) {
	s.mu.Lock()
	wake := s.followUpWake
	s.mu.Unlock()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	all := true
	for {
		var next <-chan time.Time
		if wait := s.followUpPass(ctx, all, dueInterval); wait > 0 {
			next = time.After(wait)
		}
		all = false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			all = true
		case <-wake:
		case <-next:
		}
	}
}

// followUpPass does the FollowUp of all agents that aren't busy, or only of those for which it's due. It returns how long
// the first due one that came too early has to wait, or zero without one.
func (s *Server) followUpPass(ctx context.Context, all bool, dueInterval time.Duration) (wait time.Duration) {
	s.mu.Lock()
	names := slices.Sorted(maps.Keys(s.Config.Agents))
	s.mu.Unlock()
	for _, name := range names {
		pacing := s.pace.of(name, "")
		early := dueInterval - s.clock().Sub(pacing.followedUp)
		switch {
		case all || pacing.followUpDue && early <= 0:
			s.followUpIfFree(ctx, name)
		case pacing.followUpDue && (wait == 0 || early < wait):
			wait = early
		}
	}
	return wait
}

func (s *Server) wakeFollowUps() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.followUpWake <- struct{}{}:
	default:
	}
}

// commented makes a FollowUp due for the agents with an open question on repo's issue. Comments elsewhere can't answer
// one.
func (s *Server) commented(repo string, issue int) {
	if s.Questions == nil {
		return
	}
	s.mu.Lock()
	names := slices.Collect(maps.Keys(s.Config.Agents))
	s.mu.Unlock()
	for _, name := range names {
		if slices.ContainsFunc(s.Questions.List(name), func(q githubissues.Question) bool {
			return strings.EqualFold(q.Repo, repo) && q.Issue == issue
		}) {
			s.pace.needsFollowUp(name)
			s.wakeFollowUps()
		}
	}
}

// runEnded makes room for another run of rec's agent.
func (s *Server) runEnded(rec *RunRecord) {
	s.runs.end(rec)
	// The queue can be empty, and then nothing else does a FollowUp that became due during the run.
	s.wakeFollowUps()
}

func (s *Server) followUpIfFree(ctx context.Context, name string) {
	unlock, err := s.lookups.Lock(ctx, name)
	if err != nil {
		return
	}
	defer unlock()
	agent, ok := s.agentConfig(name)
	if ok && agent.Reconciler != nil && !s.isBusy(name) {
		s.followUp(ctx, name, agent)
	}
}

// followUp does the FollowUp of an agent's reconciler, and queues what it returns as urgent.
func (s *Server) followUp(ctx context.Context, name string, agent fleet.Agent) {
	src, err := s.triggerSource(name, agent)
	if err != nil {
		// Logged when the config was loaded.
		return
	}
	f, ok := src.(reconcile.FollowUp)
	if !ok {
		return
	}
	s.pace.followedUp(name, s.clock())
	for _, key := range f.FollowUp(ctx) {
		if err := s.queue.Enqueue(workqueue.WorkKey{Agent: name, Source: discovery.Source, Key: key}, urgent); err != nil {
			clog.FromContext(ctx).Error("queue urgent work failed, a poll has to find it", "agent", name, "key", key, "err", err)
		}
	}
}

// runQueued runs an agent on the item that key names, postpones the item, or returns nil to drop it. Before routine
// work, it does a FollowUp when one is due or the last is older than followUpInterval.
func (s *Server) runQueued(ctx context.Context, key workqueue.WorkKey, priority int, pollInterval time.Duration) error {
	p, err := s.prepareQueued(ctx, key, priority < urgent, pollInterval)
	if p == nil || err != nil {
		return err
	}
	s.execute(ctx, p)
	if ctx.Err() != nil {
		// hl-agentd is stopping: the run isn't over.
		return ctx.Err()
	}
	logCompleted(ctx, "queued run completed", s.runs.copyOf(p.record))
	if !p.neverStarted {
		return nil
	}
	if pause, ok := s.paused(key.Agent); ok {
		return postpone("agent paused: "+pause.Reason, pause.Until)
	}
	// Another run that did start has cleared the pause.
	return postpone("run failed before the agent started", s.clock())
}

// prepareQueued prepares a run on the item that key names, or returns nil when the item needs no work.
func (s *Server) prepareQueued(ctx context.Context, key workqueue.WorkKey, routine bool, pollInterval time.Duration) (*preparedRun, error) {
	log := clog.FromContext(ctx).With("agent", key.Agent, "key", key.Key)
	unlock, err := s.lookups.Lock(ctx, key.Agent)
	if err != nil {
		return nil, err
	}
	defer unlock()

	agent, ok := s.agentConfig(key.Agent)
	if !ok || agent.Reconciler == nil {
		log.Info("dropping queued work: the agent is gone or has no reconciler")
		return nil, nil
	}
	pacing := s.pace.of(key.Agent, key.Key)
	repo, label, err := reconcile.ParseItemKey(key.Key)
	if err != nil {
		return nil, err
	}
	// Before the lookup, so that waiting costs no GitHub calls.
	if err := s.cantStart(key.Agent, agent, repo, label, pacing, routine); err != nil {
		return nil, err
	}
	if routine {
		// The agent can be busy each time followUpAll comes by. A due one can't wait, or this run would start before it.
		if pacing.followUpDue || s.clock().Sub(pacing.followedUp) >= min(followUpInterval, pollInterval) {
			s.followUp(ctx, key.Agent, agent)
		}
		// followUpAll can also have found some while this waited for the lock.
		if s.queue.HasReady(key.Agent, urgent) {
			return nil, postpone("urgent work goes first", s.clock())
		}
	}

	now := s.clock()
	s.pace.lookedUp(key.Agent, key.Key, now, now.Add(min(lookupInterval, pollInterval)))
	item, err := s.lookUp(ctx, key, agent)
	switch {
	case errors.Is(err, reconcile.ErrNotAKey), err != nil && ctx.Err() != nil:
		return nil, err
	case errors.Is(err, reconcile.ErrNotReady):
		return nil, postpone(reconcile.ErrNotReady.Error(), now.Add(min(notReadyRetry, pollInterval)))
	case err != nil:
		return nil, postpone(err.Error(), s.clock().Add(failedRetry))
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
		return nil, postpone(err.Error(), s.clock().Add(failedRetry))
	}
	p, err := s.prepare(ctx, req)
	retry := s.clock().Add(failedRetry)
	switch {
	case err == nil:
		return p, nil
	case ctx.Err() != nil:
		return nil, err
	case errors.Is(err, ErrRateLimitReached):
		return nil, postpone(err.Error(), s.nextSlot(key.Agent, agent))
	case errors.Is(err, ErrUsageLimitReached):
		// Not until the plan's reset: the limit rises before it.
		s.pace.usageRefused(key.Agent, retry)
	}
	return nil, postpone(err.Error(), retry)
}

// cantStart returns an error that postpones repo's item with label when its agent can't start on it now.
func (s *Server) cantStart(name string, agent fleet.Agent, repo, label string, pacing pacing, routine bool) error {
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
	// An answer has changed the item since, and has to go before other work.
	if routine && now.Before(pacing.lookupAt) {
		return postpone("looked up a moment ago", pacing.lookupAt)
	}
	// Whole minutes, so that all of the agent's items are ready at once and the first in line goes.
	retry := now.Truncate(busyRetry).Add(busyRetry)
	if s.isBusy(name) {
		return postpone("agent already running", retry)
	}
	if s.held(name, label) {
		return postpone("an interrupted run may still be working on it", retry)
	}
	if s.isWorkedOn(name, agent, repo, label) {
		return postpone("another run is working on it", retry)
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
// while no run of the agent works on the item, or a review in progress would be taken for an abandoned one.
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
	return r.Resolver(agent.Repos, s.tokenFor(key.Agent, agent)).Resolve(ctx, key.Key)
}

func postpone(reason string, until time.Time) error {
	return fmt.Errorf("%s: %w", reason, workqueue.RequeueAt(until))
}

// nextDay returns the next midnight UTC, when the daily attempts reset.
func nextDay(now time.Time) time.Time {
	return now.Truncate(24 * time.Hour).Add(24 * time.Hour)
}

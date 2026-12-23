package dispatcher

import (
	"context"
	"maps"
	"sync"
	"time"
)

// pace knows when agents may look for queued work again. The zero value has no
// agents and is ready to use.
type pace struct {
	mu     sync.Mutex
	agents map[string]*agentPace
}

type agentPace struct {
	interval time.Duration
	// since is when the schedule was loaded or the last routine run ended.
	since time.Time
	// usageRefused is when the usageLimit last refused a run.
	usageRefused time.Time
	// followedUp is when the agent's trigger last did its FollowUp.
	followedUp time.Time
	// lookups has when each item was last looked up, by its key.
	lookups map[string]time.Time
}

// pacing is what an agent's schedule means for one of its items.
type pacing struct {
	interval time.Duration
	// routineAt is when the item can start as routine work.
	routineAt time.Time
	// usageAt is when to check the usageLimit again.
	usageAt time.Time
	// followedUp is when the agent's trigger last did its FollowUp.
	followedUp time.Time
}

// update makes intervals, by agent, the only schedules. An agent whose interval
// is new waits for a full one.
func (p *pace) update(intervals map[string]time.Duration, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agents == nil {
		p.agents = map[string]*agentPace{}
	}
	maps.DeleteFunc(p.agents, func(agent string, a *agentPace) bool { return intervals[agent] != a.interval })
	for agent, interval := range intervals {
		if p.agents[agent] == nil {
			p.agents[agent] = &agentPace{interval: interval, since: now, lookups: map[string]time.Time{}}
		}
	}
}

// of returns the pacing of an agent's item, or false when the agent has no
// schedule.
func (p *pace) of(agent, key string) (pacing, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.agents[agent]
	if a == nil {
		return pacing{}, false
	}
	last := a.since
	if at := a.lookups[key]; at.After(last) {
		last = at
	}
	return pacing{
		interval:   a.interval,
		routineAt:  last.Add(a.interval),
		usageAt:    a.usageRefused.Add(a.interval),
		followedUp: a.followedUp,
	}, true
}

func (p *pace) routineRunEnded(agent string, now time.Time) {
	p.change(agent, func(a *agentPace) { a.since = now })
}

func (p *pace) usageRefused(agent string, now time.Time) {
	p.change(agent, func(a *agentPace) { a.usageRefused = now })
}

func (p *pace) followedUp(agent string, now time.Time) {
	p.change(agent, func(a *agentPace) { a.followedUp = now })
}

func (p *pace) lookedUp(agent, key string, now time.Time) {
	p.change(agent, func(a *agentPace) {
		maps.DeleteFunc(a.lookups, func(_ string, at time.Time) bool { return now.Sub(at) >= a.interval })
		a.lookups[key] = now
	})
}

func (p *pace) change(agent string, f func(*agentPace)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.agents[agent]; a != nil {
		f(a)
	}
}

// agentLocks has a lock per agent. The zero value is ready to use.
type agentLocks struct {
	mu      sync.Mutex
	byAgent map[string]chan struct{}
}

// lock waits for agent's lock, or fails once ctx is done.
func (l *agentLocks) lock(ctx context.Context, agent string) (unlock func(), err error) {
	l.mu.Lock()
	if l.byAgent == nil {
		l.byAgent = map[string]chan struct{}{}
	}
	held, ok := l.byAgent[agent]
	if !ok {
		held = make(chan struct{}, 1)
		l.byAgent[agent] = held
	}
	l.mu.Unlock()
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

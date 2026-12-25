package dispatcher

import (
	"context"
	"maps"
	"sync"
	"time"
)

// pace knows when agents may do again what costs GitHub calls or a microVM. The zero value is ready to use.
type pace struct {
	mu     sync.Mutex
	agents map[string]*agentPace
}

type agentPace struct {
	// usageAt is when to check the usageLimit again.
	usageAt time.Time
	// followedUp is when the agent's reconciler last did its FollowUp.
	followedUp time.Time
	// followUpDue is set when something happened since then that a FollowUp has to look at.
	followUpDue bool
	// lookupAt has when each item can be looked up again, by its key.
	lookupAt map[string]time.Time
}

// pacing is what pace knows about one of an agent's items.
type pacing struct {
	usageAt     time.Time
	followedUp  time.Time
	followUpDue bool
	lookupAt    time.Time
}

func (p *pace) of(agent, key string) (item pacing) {
	p.change(agent, func(a *agentPace) {
		item = pacing{usageAt: a.usageAt, followedUp: a.followedUp, followUpDue: a.followUpDue, lookupAt: a.lookupAt[key]}
	})
	return item
}

func (p *pace) usageRefused(agent string, again time.Time) {
	p.change(agent, func(a *agentPace) { a.usageAt = again })
}

// followedUp has to be called before the FollowUp, which can miss what happens while it reads GitHub.
func (p *pace) followedUp(agent string, now time.Time) {
	p.change(agent, func(a *agentPace) { a.followedUp, a.followUpDue = now, false })
}

func (p *pace) needsFollowUp(agent string) {
	p.change(agent, func(a *agentPace) { a.followUpDue = true })
}

func (p *pace) lookedUp(agent, key string, now, again time.Time) {
	p.change(agent, func(a *agentPace) {
		maps.DeleteFunc(a.lookupAt, func(_ string, at time.Time) bool { return !now.Before(at) })
		a.lookupAt[key] = again
	})
}

func (p *pace) change(agent string, f func(*agentPace)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agents == nil {
		p.agents = map[string]*agentPace{}
	}
	a := p.agents[agent]
	if a == nil {
		a = &agentPace{lookupAt: map[string]time.Time{}}
		p.agents[agent] = a
	}
	f(a)
}

// agentLocks has a lock per agent. The zero value is ready to use.
type agentLocks struct {
	mu      sync.Mutex
	byAgent map[string]chan struct{}
}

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

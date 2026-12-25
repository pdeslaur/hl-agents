package discovery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// EventPriority is the workqueue priority of work from events. Work that a poll finds has priority 0.
const EventPriority = 1

const maxWaitingChanges = 1024

// Change names an issue or a pull request that may have changed.
type Change struct {
	Repo        string
	Number      int
	PullRequest bool
}

// changes holds the Changes to read from GitHub, each once.
type changes struct {
	mu sync.Mutex
	// waiting has when each may be read.
	waiting map[Change]time.Time
	// nextRead has when each that was just read may be read again.
	nextRead map[Change]time.Time
	added    chan struct{}
}

func newChanges() *changes {
	return &changes{waiting: map[Change]time.Time{}, nextRead: map[Change]time.Time{}, added: make(chan struct{}, 1)}
}

// add reports false when there's no room for c.
func (q *changes) add(c Change) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.waiting[c]; ok {
		return true
	}
	if len(q.waiting) >= maxWaitingChanges {
		return false
	}
	readyAt := time.Now()
	if next := q.nextRead[c]; next.After(readyAt) {
		readyAt = next
	}
	q.waiting[c] = readyAt
	select {
	case q.added <- struct{}{}:
	default:
	}
	return true
}

// take removes the Change to read now. Without one, it returns when the first is ready, or zero if there's none.
func (q *changes) take(interval time.Duration) (c Change, readyAt time.Time, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for waiting, at := range q.waiting {
		if readyAt.IsZero() || at.Before(readyAt) {
			c, readyAt = waiting, at
		}
	}
	now := time.Now()
	if readyAt.IsZero() || readyAt.After(now) {
		return Change{}, readyAt, false
	}
	delete(q.waiting, c)
	for read, next := range q.nextRead {
		if !next.After(now) {
			delete(q.nextRead, read)
		}
	}
	q.nextRead[c] = now.Add(interval)
	return c, readyAt, true
}

// Offer has RunChanges read c, unless no agent wants such items of its repository. It reports false when too many
// others wait. It doesn't call GitHub.
func (p *Poller) Offer(c Change) bool {
	repos := p.router.watched()
	i := slices.IndexFunc(repos, func(w watched) bool { return strings.EqualFold(w.repo, c.Repo) })
	if i < 0 || c.PullRequest && !repos[i].kinds.PullRequests || !c.PullRequest && !repos[i].kinds.Issues {
		return true
	}
	// One spelling, so that equal ones merge.
	c.Repo = repos[i].repo
	return p.changes.add(c)
}

// RunChanges reads what Offer accepted and queues it with EventPriority, until ctx ends. It reads one item at most once
// per interval.
func (p *Poller) RunChanges(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		c, readyAt, ok := p.changes.take(interval)
		if ok {
			if err := p.routeChange(ctx, c); err != nil && ctx.Err() == nil {
				clog.FromContext(ctx).Warn("read changed item failed, a poll has to find it", "repo", c.Repo, "number", c.Number, "err", err)
			}
			continue
		}
		var ready <-chan time.Time
		if !readyAt.IsZero() {
			ready = time.After(time.Until(readyAt))
		}
		select {
		case <-ctx.Done():
		case <-p.changes.added:
		case <-ready:
		}
	}
}

func (p *Poller) routeChange(ctx context.Context, c Change) error {
	token, err := p.token(ctx, c.Repo)
	if err != nil {
		return err
	}
	items, err := p.readChange(ctx, token, c)
	if errors.Is(err, github.ErrNotFound) {
		return nil
	}
	if err != nil {
		p.discardRefused(token, err)
		return err
	}
	return p.router.routeChanged(ctx, c.Repo, items)
}

// readChange returns the item that c names, or no items when it isn't open.
func (p *Poller) readChange(ctx context.Context, token string, c Change) (items reconcile.Items, err error) {
	if c.PullRequest {
		pr, err := p.client.GetPullRequest(ctx, token, c.Repo, c.Number)
		if err == nil && pr.Number == c.Number && pr.ClosedAt.IsZero() {
			items.PullRequests = []github.PullRequest{pr}
		}
		return items, err
	}
	issue, err := p.client.GetIssue(ctx, token, c.Repo, c.Number)
	// GitHub redirects a transferred issue to the one in its new repository.
	if err == nil && issue.Number == c.Number && issue.State == "open" && !issue.IsPullRequest {
		items.Issues = []github.Issue{issue}
	}
	return items, err
}

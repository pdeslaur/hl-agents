package discovery

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// EventPriority is the workqueue priority of work from events. Work that a poll finds has priority 0.
const EventPriority = 1

const maxWaitingChanges = 1024

// Change names what may have changed in Repo: the item with Number, the open pull requests and default branch whose
// latest commit is Commit, or the whole repository when Branch is its default branch. Set only one of these.
type Change struct {
	Repo   string
	Number int
	// PullRequest says that Number is a pull request, not an issue. If it's wrong, nothing is queued.
	PullRequest bool
	Commit      string
	Branch      string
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
	w, ok := p.router.watch(c.Repo)
	if !ok || !c.wantedBy(w.kinds) {
		return true
	}
	// One spelling, so that equal ones merge.
	c.Repo = w.repo
	return p.changes.add(c)
}

func (c Change) wantedBy(kinds reconcile.ItemKinds) bool {
	switch {
	case c.Branch != "":
		return true
	case c.Commit != "":
		return kinds.PullRequests || kinds.DefaultBranch
	case c.PullRequest:
		return kinds.PullRequests
	default:
		return kinds.Issues
	}
}

// RunChanges reads what Offer accepted and queues it, until ctx ends. Work goes in with EventPriority, but what it finds
// after a push to the default branch goes in as polled work. It reads one Change at most once per interval.
func (p *Poller) RunChanges(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		c, readyAt, ok := p.changes.take(interval)
		if ok {
			if err := p.routeChange(ctx, c); err != nil && ctx.Err() == nil {
				clog.FromContext(ctx).Warn("read change failed, a poll has to find it", "change", c, "err", err)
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
	if c.Branch != "" {
		return p.routePush(ctx, token, c)
	}
	items, err := p.readChange(ctx, token, c)
	p.discardRefused(token, err)
	if errors.Is(err, github.ErrNotFound) {
		err = nil
	}
	// Also after an error: a commit's pull requests and branch are read separately.
	return errors.Join(err, p.router.routeChanged(ctx, c.Repo, items))
}

// routePush polls the repository of c when its default branch is the one that c names.
func (p *Poller) routePush(ctx context.Context, token string, c Change) error {
	branch, err := p.client.GetDefaultBranch(ctx, token, c.Repo)
	if err != nil {
		p.discardRefused(token, err)
		return err
	}
	w, ok := p.router.watch(c.Repo)
	if branch != c.Branch || !ok {
		return nil
	}
	return p.pollRepo(ctx, w)
}

// readChange returns the open items and the default branch that c names. After an error, it returns what it could read.
func (p *Poller) readChange(ctx context.Context, token string, c Change) (items reconcile.Items, err error) {
	if c.Commit != "" {
		w, _ := p.router.watch(c.Repo)
		// Without Head, or a check would queue audits.
		w.kinds = reconcile.ItemKinds{PullRequests: w.kinds.PullRequests, DefaultBranch: w.kinds.DefaultBranch}
		items, err := p.read(ctx, token, w)
		items.PullRequests = slices.DeleteFunc(items.PullRequests, func(pr github.PullRequest) bool { return pr.Head.SHA != c.Commit })
		if items.DefaultBranch != nil && items.DefaultBranch.Commit != c.Commit {
			items.DefaultBranch = nil
		}
		return items, err
	}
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

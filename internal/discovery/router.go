// Package discovery reads each GitHub repository once for all agents, and queues the items that their reconcilers want.
package discovery

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// Source is the workqueue.WorkKey Source of the items in GitHub repositories.
const Source = "github"

// MatcherFunc returns the Matcher for the reconciler of an agent.
type MatcherFunc func(name string, agent fleet.Agent) (reconcile.Matcher, error)

// Router queues the items of repositories for the agents that want them. Create it with NewRouter.
type Router struct {
	queue *workqueue.Queue

	mu sync.Mutex
	// routes are sorted by agent.
	routes []route
}

type route struct {
	agent   string
	repos   []string
	matcher reconcile.Matcher
}

// NewRouter returns a Router without agents that adds to queue.
func NewRouter(queue *workqueue.Queue) *Router { return &Router{queue: queue} }

// SetAgents replaces the agents to queue items for by those of agents with a reconciler. The others have
// nothing to look for. It logs and leaves out an agent that matcherFor fails for.
func (r *Router) SetAgents(ctx context.Context, agents map[string]fleet.Agent, matcherFor MatcherFunc) {
	var routes []route
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		agent := agents[name]
		if agent.Reconciler == nil {
			continue
		}
		matcher, err := matcherFor(name, agent)
		if err != nil {
			clog.FromContext(ctx).Error("not looking for work: can't use the agent's reconciler", "agent", name, "err", err)
			continue
		}
		routes = append(routes, route{agent: name, repos: agent.Repos, matcher: matcher})
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes = routes
}

// Route queues each of repo's items for every agent that wants it. An item that already waits for an agent, or that
// the agent works on, stays as it is.
func (r *Router) Route(ctx context.Context, repo string, items reconcile.Items) error {
	return r.queue.Add(r.match(ctx, repo, items))
}

// routeChanged is Route for items that just changed: they go before those of Route, and an item that an agent works on
// gets another turn.
func (r *Router) routeChanged(ctx context.Context, repo string, items reconcile.Items) error {
	var errs []error
	for _, key := range r.match(ctx, repo, items) {
		errs = append(errs, r.queue.Enqueue(key, EventPriority))
	}
	return errors.Join(errs...)
}

// match returns the keys of repo's items for every agent that wants them.
func (r *Router) match(ctx context.Context, repo string, items reconcile.Items) []workqueue.WorkKey {
	var keys []workqueue.WorkKey
	for _, rt := range r.current() {
		// Agents keep state by the repository as they spell it.
		i := slices.IndexFunc(rt.repos, func(own string) bool { return strings.EqualFold(own, repo) })
		if i < 0 {
			continue
		}
		matched, err := rt.matcher.Match(rt.repos[i], items)
		if err != nil {
			clog.FromContext(ctx).Error("match items failed", "agent", rt.agent, "repo", repo, "err", err)
			continue
		}
		for _, key := range matched {
			keys = append(keys, workqueue.WorkKey{Agent: rt.agent, Source: Source, Key: key})
		}
	}
	return keys
}

func (r *Router) current() []route {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.routes
}

// watched is a repository, with what the agents that watch it need to know.
type watched struct {
	repo  string
	kinds reconcile.ItemKinds
}

// watch returns the repository that repo names in any spelling, or false when no agent watches it.
func (r *Router) watch(repo string) (watched, bool) {
	repos := r.watched()
	i := slices.IndexFunc(repos, func(w watched) bool { return strings.EqualFold(w.repo, repo) })
	if i < 0 {
		return watched{}, false
	}
	return repos[i], true
}

// watched returns the repositories of all agents, each once.
func (r *Router) watched() []watched {
	var out []watched
	for _, rt := range r.current() {
		kinds := rt.matcher.Kinds()
		for _, repo := range rt.repos {
			i := slices.IndexFunc(out, func(w watched) bool { return strings.EqualFold(w.repo, repo) })
			if i < 0 {
				i = len(out)
				out = append(out, watched{repo: repo})
			}
			k := &out[i].kinds
			k.Issues = k.Issues || kinds.Issues
			k.PullRequests = k.PullRequests || kinds.PullRequests
			k.DefaultBranch = k.DefaultBranch || kinds.DefaultBranch
			k.Head = k.Head || kinds.Head
		}
	}
	return out
}

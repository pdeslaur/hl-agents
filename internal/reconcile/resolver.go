package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrNotAKey means that a Resolver can't ever look up a key, because it's malformed or of another reconciler's kind.
var ErrNotAKey = errors.New("not a work item key of this reconciler")

// ErrNotReady means that an item can need work soon, and that no event on GitHub will say when.
var ErrNotReady = errors.New("not ready yet")

// Resolver looks up one item of a reconciler by its key.
type Resolver interface {
	// Resolve checks GitHub again and returns the item that key names, or nil when it no longer needs work. It
	// returns ErrNotAKey when key is malformed or of another reconciler's kind, ErrNotReady when the item has to be
	// looked up again soon, and another error when GitHub can't be read.
	//
	// It doesn't check the item's attempts, or whether an interrupted run still works on it. Check the attempts after
	// Resolve, because it can reset them.
	Resolve(ctx context.Context, key string) (*WorkItem, error)
}

// FollowUp is implemented by a Source that has more to look after on GitHub than new items, such as the open questions
// of its agent. Lists don't show it.
type FollowUp interface {
	// FollowUp does that, and returns the keys of the items that should go before others. It's safe to call
	// while the agent has runs going.
	FollowUp(ctx context.Context) []string
}

// ItemKey returns the key of the WorkItem with this repo and label, such as owner/app/issue-42.
func ItemKey(repo, label string) string {
	return repo + "/" + label
}

// ParseItemKey returns the repo and label that ItemKey made key from.
func ParseItemKey(key string) (repo, label string, err error) {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return "", "", fmt.Errorf(`work item key %q is not in "owner/name/label" form: %w`, key, ErrNotAKey)
	}
	return parts[0] + "/" + parts[1], parts[2], nil
}

// ResolveFunc returns the item with label in repo, or nil when it no longer needs work. Its errors are those of
// Resolver.Resolve.
type ResolveFunc func(ctx context.Context, repo, token, label string) (*WorkItem, error)

type resolver struct {
	repos    []string
	tokenFor TokenFunc
	resolve  ResolveFunc
}

// NewResolver returns a Resolver that calls resolve for the items in repos, with the repo as it's spelled there. The
// items in other repositories need no work.
func NewResolver(repos []string, tokenFor TokenFunc, resolve ResolveFunc) Resolver {
	return &resolver{repos: repos, tokenFor: tokenFor, resolve: resolve}
}

func (r *resolver) Resolve(ctx context.Context, key string) (*WorkItem, error) {
	repo, label, err := ParseItemKey(key)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(r.repos, func(own string) bool { return strings.EqualFold(own, repo) })
	if i < 0 {
		return nil, nil
	}
	repo = r.repos[i]
	var token string
	if r.tokenFor != nil {
		if token, err = r.tokenFor(ctx, repo); err != nil {
			return nil, fmt.Errorf("resolve %s: mint token: %w", key, err)
		}
	}
	item, err := r.resolve(ctx, repo, token, label)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", key, err)
	}
	return item, nil
}

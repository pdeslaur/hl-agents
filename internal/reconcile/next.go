package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/chainguard-dev/clog"
)

// NextInRepos returns the first item that next finds in repos, or nil when there's none. A repository that can't be
// read is logged and passed over, and it's an error only when none can be read. name is the reconciler's, for messages.
func NextInRepos(ctx context.Context, name string, repos []string, tokenFor TokenFunc, next func(ctx context.Context, repo, token string) (*WorkItem, error)) (*WorkItem, error) {
	log := clog.FromContext(ctx)
	var errs []error
	polled := false
	for _, repo := range repos {
		var tok string
		if tokenFor != nil {
			var err error
			tok, err = tokenFor(ctx, repo)
			if err != nil {
				log.Warn(name+" reconciler: mint token failed", "repo", repo, "err", err)
				errs = append(errs, fmt.Errorf("mint token %s: %w", repo, err))
				continue
			}
		}
		item, err := next(ctx, repo, tok)
		if err != nil {
			log.Warn(name+" reconciler: poll failed", "repo", repo, "err", err)
			errs = append(errs, fmt.Errorf("poll %s: %w", repo, err))
			continue
		}
		polled = true
		if item != nil {
			return item, nil
		}
	}
	if !polled && len(errs) > 0 {
		return nil, fmt.Errorf("%s reconciler: all repositories failed: %w", name, errors.Join(errs...))
	}
	return nil, nil
}

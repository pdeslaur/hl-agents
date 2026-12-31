package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// Poller reads the repositories of a Router's agents, and gives it what they have or what changed. Create it with
// NewPoller.
type Poller struct {
	router   *Router
	client   *github.Client
	auth     *githubauth.CachedMinter
	identity string
	changes  *changes
}

// NewPoller returns a Poller that reads with the tokens of identity, which never leave the host. Without auth, it
// reads public repositories without a token.
func NewPoller(router *Router, client *github.Client, auth githubauth.Minter, identity string) *Poller {
	p := &Poller{router: router, client: client.WithETags(), identity: identity, changes: newChanges()}
	if auth != nil {
		p.auth = &githubauth.CachedMinter{Minter: auth}
	}
	return p
}

// Run polls now and then once per interval, which must be above zero, until ctx ends.
func (p *Poller) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		p.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *Poller) poll(ctx context.Context) {
	for _, w := range p.router.watched() {
		err := p.pollRepo(ctx, w)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			clog.FromContext(ctx).Warn("poll repository failed", "repo", w.repo, "err", err)
		}
	}
}

// pollRepo also routes what it could read of w when the rest failed.
func (p *Poller) pollRepo(ctx context.Context, w watched) error {
	token, err := p.token(ctx, w.repo)
	if err != nil {
		return err
	}
	items, err := p.read(ctx, token, w)
	p.discardRefused(token, err)
	// Also after an unchanged answer: lists don't show everything that makes an item need work.
	return errors.Join(err, p.router.Route(ctx, w.repo, items))
}

func (p *Poller) token(ctx context.Context, repo string) (string, error) {
	if p.auth == nil {
		return "", nil
	}
	token, err := p.auth.Token(ctx, githubauth.TokenRequest{Repo: repo, Identity: p.identity})
	if err != nil {
		return "", fmt.Errorf("mint token: %w", err)
	}
	return token, nil
}

// discardRefused stops reusing token when err says that GitHub refused it.
func (p *Poller) discardRefused(token string, err error) {
	var status *github.StatusError
	if p.auth != nil && errors.As(err, &status) && status.StatusCode == http.StatusUnauthorized {
		p.auth.Discard(token)
	}
}

func (p *Poller) read(ctx context.Context, token string, w watched) (reconcile.Items, error) {
	var items reconcile.Items
	var issuesErr, prsErr, branchErr, headErr error
	if w.kinds.Issues {
		items.Issues, issuesErr = p.client.ListAllOpenIssues(ctx, token, w.repo)
	}
	if w.kinds.PullRequests {
		if items.PullRequests, prsErr = p.client.ListAllOpenPullRequests(ctx, token, w.repo); prsErr != nil {
			// Those with an open pull request would be queued.
			items.Issues = nil
		}
	}
	if w.kinds.DefaultBranch {
		var branch reconcile.Branch
		if branch, branchErr = reconcile.ReadDefaultBranch(ctx, p.client, token, w.repo); branchErr == nil {
			items.DefaultBranch = &branch
		}
	}
	if w.kinds.Head {
		var head reconcile.Head
		if head, headErr = reconcile.ReadHead(ctx, p.client, token, w.repo); headErr == nil {
			items.Head = &head
		}
	}
	return items, errors.Join(issuesErr, prsErr, branchErr, headErr)
}

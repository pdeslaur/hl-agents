package githubevents

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/chainguard-dev/clog"
)

const (
	attemptTimeout = 3 * time.Second
	sendTimeout    = 10 * time.Second
	firstRetry     = 250 * time.Millisecond
	drainTimeout   = 5 * time.Second
)

// Run sends events until ctx is done, and then what still waits, for a few seconds at most.
// Stop the HTTP server before ctx, or events that arrive later are lost.
func (r *Receiver) Run(ctx context.Context) {
	sendCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(drainTimeout, cancel) })
	defer stop()

	for {
		if sendCtx.Err() != nil {
			if n := len(r.events); n > 0 {
				clog.FromContext(ctx).Error("dropped events at shutdown", "count", n)
			}
			return
		}
		select {
		case e := <-r.events:
			r.send(sendCtx, e)
			continue
		default:
		}
		select {
		case e := <-r.events:
			r.send(sendCtx, e)
		case <-ctx.Done():
			return
		}
	}
}

func (r *Receiver) send(ctx context.Context, e event) {
	log := clog.FromContext(ctx).With("type", e.eventType, "repo", e.repo, "id", e.id)
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	for wait := firstRetry; ; wait *= 2 {
		retry, err := r.post(ctx, e)
		if err == nil {
			log.Info("sent event")
			return
		}
		if retry {
			select {
			case <-time.After(wait):
				continue
			case <-ctx.Done():
			}
		}
		log.Error("dropped an event that couldn't be sent", "err", err)
		return
	}
}

// post sends the event once. If it fails, retry says whether another attempt can help.
func (r *Receiver) post(ctx context.Context, e event) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(e.data))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("ce-specversion", "1.0")
	req.Header.Set("ce-type", e.eventType)
	req.Header.Set("ce-source", "https://github.com")
	req.Header.Set("ce-subject", e.repo)
	req.Header.Set("ce-id", e.id)
	resp, err := r.client.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	// Reading the answer lets the connection be used again.
	_, _ = io.CopyN(io.Discard, resp.Body, 4096)
	if resp.StatusCode/100 == 2 {
		return false, nil
	}
	retry = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
	return retry, fmt.Errorf("the events URL answered %s", resp.Status)
}

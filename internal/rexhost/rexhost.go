// Package rexhost reaches hl-agentd from another machine through the Rex
// server on its host, without SSH, and shows its runs in the Rex app there.
package rexhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/rex"
)

const (
	// holderSeconds ends a forward that nothing closes. It has to outlast a first clone of a repository.
	holderSeconds = "900"
	// selectTries and selectWait give the Rex app time to notice a session that just opened.
	selectTries = 5
	selectWait  = 500 * time.Millisecond
)

// ErrRemoteControlOff means that the Rex app refuses actions from other clients, as it does by default.
var ErrRemoteControlOff = rex.ErrRemoteControlOff

// Host is a machine that runs hl-agentd and a Rex server.
type Host struct {
	// Rex is the server's label in `rex hosts`.
	Rex string
	// Socket is the path to hl-agentd's Unix socket on the host.
	Socket string
	// RexBin is the local rex, found in PATH when empty.
	RexBin string

	// exec replaces rex.Client's default in tests.
	exec func(ctx context.Context, name string, args ...string) ([]byte, int, error)
}

// StartInteractive asks hl-agentd to start or resume an interactive run, and returns its record.
func (h Host) StartInteractive(ctx context.Context, req dispatcher.InteractiveRequest) (_ dispatcher.RunRecord, err error) {
	sock, closeForward, err := h.forward(ctx)
	if err != nil {
		return dispatcher.RunRecord{}, err
	}
	defer func() { err = errors.Join(err, closeForward()) }()
	return postInteractive(ctx, sock, req)
}

func postInteractive(ctx context.Context, sock string, req dispatcher.InteractiveRequest) (dispatcher.RunRecord, error) {
	var rec dispatcher.RunRecord
	raw, err := json.Marshal(req)
	if err != nil {
		return rec, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/interactive", bytes.NewReader(raw))
	if err != nil {
		return rec, err
	}
	hr.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Do(hr)
	if err != nil {
		return rec, fmt.Errorf("reach hl-agentd: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return rec, fmt.Errorf("read hl-agentd's response: %w", err)
	}
	// hl-agentd names the agent it doesn't know, unlike the path it doesn't.
	if resp.StatusCode == http.StatusNotFound && strings.HasPrefix(string(body), "404 page not found") {
		return rec, errors.New("hl-agentd on the host doesn't support interactive runs: update it with `hl host apply`")
	}
	if resp.StatusCode != http.StatusOK {
		return rec, errors.New(strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return rec, fmt.Errorf("parse hl-agentd's response: %w", err)
	}
	return rec, nil
}

// forward makes hl-agentd's socket available on this machine until closeForward is called.
func (h Host) forward(ctx context.Context) (sock string, closeForward func() error, _ error) {
	// A forward lives in a session. One of its own keeps it out of the sessions that agents work in.
	server := h.server()
	holder, err := server.New(ctx, "hl agent", "", false, "/usr/bin/sleep", holderSeconds)
	var failed *rex.Error
	if errors.As(err, &failed) {
		return "", nil, fmt.Errorf("reach the Rex server %q, which must be in `rex hosts`: %w", h.Rex, err)
	}
	if err != nil || holder.ID == "" {
		return "", nil, fmt.Errorf("rex new returned no session: %s", holder.Output)
	}
	// Clean up even when ctx was canceled.
	cleanCtx := context.WithoutCancel(ctx)
	killHolder := func() error { return server.Kill(cleanCtx, holder.ID) }

	dir, err := os.MkdirTemp("", "hl-agent")
	if err != nil {
		return "", nil, errors.Join(err, killHolder())
	}
	sock = filepath.Join(dir, "sock")
	cleanUp := func() error { return errors.Join(killHolder(), os.RemoveAll(dir)) }
	stop, err := server.Forward(ctx, holder.ID, sock, h.Socket)
	if err != nil {
		return "", nil, errors.Join(err, cleanUp())
	}
	return sock, func() error {
		stop()
		return cleanUp()
	}, nil
}

// Show brings the session to the front in this machine's Rex app. It returns ErrRemoteControlOff if the app
// doesn't allow that.
func (h Host) Show(ctx context.Context, sessionID string) error {
	local, err := rex.Client{Bin: h.RexBin, Exec: h.exec}.Apps(ctx)
	if err != nil {
		return err
	}
	server := h.server()
	remote, err := server.Apps(ctx)
	if err != nil {
		return err
	}
	app, err := sameApp(local, remote)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		err = server.SelectSession(ctx, app, sessionID)
		if err == nil || errors.Is(err, ErrRemoteControlOff) || try == selectTries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(selectWait):
		}
	}
}

// sameApp returns the ID that this machine's Rex app has on the remote server, given the apps on each.
func sameApp(local, remote []rex.App) (string, error) {
	for _, l := range local {
		for _, r := range remote {
			if l.Label != "" && l.Label == r.Label {
				return r.ID, nil
			}
		}
	}
	return "", errors.New("the Rex app on this machine isn't connected to the host")
}

func (h Host) server() rex.Client { return rex.Client{Bin: h.RexBin, Host: h.Rex, Exec: h.exec} }

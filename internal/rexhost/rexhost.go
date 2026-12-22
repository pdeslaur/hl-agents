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
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

const (
	connectTimeout = 15 * time.Second
	// holderSeconds ends a forward that nothing closes. It has to outlast a first clone of a repository.
	holderSeconds = "900"
	// selectTries and selectWait give the Rex app time to notice a session that just opened.
	selectTries = 5
	selectWait  = 500 * time.Millisecond
)

// ErrRemoteControlOff means that the Rex app refuses actions from other clients, as it does by default.
var ErrRemoteControlOff = errors.New("Remote Control is off in the Rex app")

// Host is a machine that runs hl-agentd and a Rex server.
type Host struct {
	// Rex is the server's label in `rex hosts`.
	Rex string
	// Socket is the path to hl-agentd's Unix socket on the host.
	Socket string
	// RexBin is the local rex, found in PATH when empty.
	RexBin string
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
	out, err := h.rex(ctx, "new", "hl agent", "--shell=none", "--json", "--", "/usr/bin/sleep", holderSeconds)
	if err != nil {
		return "", nil, fmt.Errorf("reach the Rex server %q, which must be in `rex hosts`: %w", h.Rex, err)
	}
	var holder struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(out, &holder); err != nil || holder.SessionID == "" {
		return "", nil, fmt.Errorf("rex new returned no session: %s", out)
	}
	// Clean up even when ctx was canceled.
	cleanCtx := context.WithoutCancel(ctx)
	killHolder := func() error {
		_, err := h.rex(cleanCtx, "kill", holder.SessionID)
		return err
	}

	dir, err := os.MkdirTemp("", "hl-agent")
	if err != nil {
		return "", nil, errors.Join(err, killHolder())
	}
	sock = filepath.Join(dir, "sock")
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, h.rexBin(), "-S", h.Rex, "forward", "new", "-s", holder.SessionID, "-L", sock+":"+h.Socket)
	cmd.Stderr = &stderr
	// Interrupted, rex removes the forward's block and socket.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return "", nil, errors.Join(err, killHolder(), os.RemoveAll(dir))
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	closeForward = func() error {
		_ = cmd.Process.Signal(syscall.SIGINT) // may have exited
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		return errors.Join(killHolder(), os.RemoveAll(dir))
	}

	deadline := time.After(connectTimeout)
	for {
		if _, err := os.Stat(sock); err == nil {
			return sock, closeForward, nil
		}
		select {
		case <-exited:
			err = fmt.Errorf("rex forward failed: %s", strings.TrimSpace(stderr.String()))
		case <-deadline:
			err = errors.New("rex forward didn't start in time")
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(50 * time.Millisecond):
			continue
		}
		return "", nil, errors.Join(err, closeForward())
	}
}

type rexClient struct {
	ClientID string `json:"client_id"`
	Info     struct {
		Kind  string `json:"kind"`
		Label string `json:"label"`
	} `json:"info"`
}

// Show brings the session to the front in this machine's Rex app. It returns ErrRemoteControlOff if the app
// doesn't allow that.
func (h Host) Show(ctx context.Context, sessionID string) error {
	local, err := h.run(ctx, "client", "ls", "--json")
	if err != nil {
		return err
	}
	remote, err := h.rex(ctx, "client", "ls", "--json")
	if err != nil {
		return err
	}
	client, err := sameApp(local, remote)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		_, err = h.rex(ctx, "-C", client, "do", "session.select", "session_id="+sessionID)
		// Rex's exit status is the same for every failure.
		if err != nil && strings.Contains(err.Error(), "not accepting actions") {
			return ErrRemoteControlOff
		}
		if err == nil || try == selectTries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(selectWait):
		}
	}
}

// sameApp returns the ID that this machine's Rex app has on the remote server. The app has another ID on each
// server, but the same label. local and remote are the output of `rex client ls --json` on each.
func sameApp(local, remote []byte) (string, error) {
	apps := func(raw []byte) ([]rexClient, error) {
		var list struct {
			Clients []rexClient `json:"clients"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("parse rex client ls output: %w", err)
		}
		var out []rexClient
		for _, c := range list.Clients {
			if c.Info.Kind == "app" && c.Info.Label != "" {
				out = append(out, c)
			}
		}
		return out, nil
	}
	here, err := apps(local)
	if err != nil {
		return "", err
	}
	there, err := apps(remote)
	if err != nil {
		return "", err
	}
	for _, l := range here {
		for _, r := range there {
			if l.Info.Label == r.Info.Label {
				return r.ClientID, nil
			}
		}
	}
	return "", errors.New("the Rex app on this machine isn't connected to the host")
}

func (h Host) rex(ctx context.Context, args ...string) ([]byte, error) {
	return h.run(ctx, append([]string{"-S", h.Rex}, args...)...)
}

func (h Host) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, h.rexBin(), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("rex %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (h Host) rexBin() string {
	if h.RexBin != "" {
		return h.RexBin
	}
	return "rex"
}

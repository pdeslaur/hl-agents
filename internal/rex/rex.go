// Package rex runs the rex command and reads its output.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var (
	// ErrNotFound means that Rex doesn't have the session, window or block.
	ErrNotFound = errors.New("not found in Rex")
	// ErrRemoteControlOff means that the Rex app refuses actions from other clients, as it does by default.
	ErrRemoteControlOff = errors.New("Remote Control is off in the Rex app")
)

// exitNotFound is what rex exits with when a session, window or block is gone.
const exitNotFound = 3

// Client runs rex commands.
type Client struct {
	// Bin is the rex to run, found in PATH when empty.
	Bin string
	// Host is the label in `rex hosts` of the server to use, this machine's when empty.
	Host string
	// Exec runs every command but Forward's, and returns its stdout and exit code. It has a default.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, int, error)
}

// Error is a rex command that failed.
type Error struct {
	Args     []string
	ExitCode int
	// Err is the failure without the command, whose arguments can be long.
	Err error

	notFound bool
	exited   bool
}

func (e *Error) Error() string { return "rex " + strings.Join(e.Args, " ") + ": " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Is makes the error match ErrNotFound when that's why the command failed.
func (e *Error) Is(target error) bool { return target == ErrNotFound && e.notFound }

// ExitCode returns the exit code of the command that err is about, or 0 when it isn't about one.
func ExitCode(err error) int {
	var failed *Error
	if errors.As(err, &failed) {
		return failed.ExitCode
	}
	return 0
}

// Exited reports whether the process that Wait waited on ended, given Wait's error. It didn't when the wait
// itself failed or timed out.
func Exited(err error) bool {
	var failed *Error
	return err == nil || errors.As(err, &failed) && failed.exited
}

// Session is a session that New opened, or that NewWindow opened a window in.
type Session struct {
	ID string
	// WindowID is the window that New or NewWindow opened, empty when Rex didn't name it.
	WindowID string
	// BlockID is the block that runs the command, empty when Rex didn't name it.
	BlockID string
	// Output is what rex printed, for error messages.
	Output string
}

// New opens a session called name that runs command in a window called window, or one that Rex names when it's
// empty. keepOpen keeps it open once the command exits.
// The caller checks the IDs it needs. Output is also set when it can't be parsed.
func (c Client) New(ctx context.Context, name, window string, keepOpen bool, command ...string) (Session, error) {
	args := []string{"new", name, "--shell=none", "--json"}
	if window != "" {
		args = append(args, "--window", window)
	}
	if keepOpen {
		args = append(args, "--keep-open")
	}
	out, err := c.run(ctx, append(append(args, "--"), command...)...)
	if err != nil {
		return Session{}, err
	}
	s := Session{Output: string(out)}
	var created struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &created); err != nil {
		return s, fmt.Errorf("parse rex new output: %w", err)
	}
	s.ID = created.SessionID
	if w := created.InitialWindows; len(w) > 0 {
		s.WindowID = w[0].WindowID
		if len(w[0].BlockIDs) > 0 {
			s.BlockID = w[0].BlockIDs[0]
		}
	}
	return s, nil
}

// NewWindow opens a window called name that runs command in a session, as New does. The session's active window
// stays active.
func (c Client) NewWindow(ctx context.Context, sessionID, name string, keepOpen bool, command ...string) (Session, error) {
	args := []string{"window", "new", name, "-s", sessionID, "--shell=none", "--focus=false", "--json"}
	if keepOpen {
		args = append(args, "--keep-open")
	}
	out, err := c.run(ctx, append(append(args, "--"), command...)...)
	if err != nil {
		return Session{}, err
	}
	s := Session{ID: sessionID, Output: string(out)}
	var created struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &created); err != nil {
		return s, fmt.Errorf("parse rex window new output: %w", err)
	}
	s.WindowID = created.WindowID
	if len(created.BlockIDs) > 0 {
		s.BlockID = created.BlockIDs[0]
	}
	return s, nil
}

// Windows returns the IDs of a session's windows. A session can have none.
func (c Client) Windows(ctx context.Context, sessionID string) ([]string, error) {
	out, err := c.run(ctx, "window", "ls", "-s", sessionID, "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Windows []struct {
			WindowID string `json:"window_id"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse rex window ls output: %w", err)
	}
	ids := make([]string, 0, len(list.Windows))
	for _, w := range list.Windows {
		ids = append(ids, w.WindowID)
	}
	return ids, nil
}

// CloseWindow closes a window and ends its commands. Its session stays open, even without windows.
func (c Client) CloseWindow(ctx context.Context, sessionID, windowID string) error {
	_, err := c.run(ctx, "window", "close", "-s", sessionID, windowID)
	return err
}

// Wait waits for the block's process to exit, up to limit unless it's zero. When the process fails, ExitCode
// returns its exit code from the error.
func (c Client) Wait(ctx context.Context, blockID string, limit time.Duration) error {
	args := []string{"wait", "--json"}
	if limit > 0 {
		args = append(args, "--for", limit.String())
	}
	out, err := c.run(ctx, append(args, blockID)...)
	var failed *Error
	if errors.As(err, &failed) {
		var ended struct {
			ExitCode *int `json:"exit_code"`
		}
		failed.exited = json.Unmarshal(out, &ended) == nil && ended.ExitCode != nil
	}
	return err
}

// Kill closes a session.
func (c Client) Kill(ctx context.Context, sessionID string) error {
	_, err := c.run(ctx, "kill", sessionID)
	return err
}

// Sessions returns the IDs of the open sessions.
func (c Client) Sessions(ctx context.Context) ([]string, error) {
	out, err := c.run(ctx, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse rex ls output: %w", err)
	}
	ids := make([]string, 0, len(list.Sessions))
	for _, s := range list.Sessions {
		ids = append(ids, s.SessionID)
	}
	return ids, nil
}

// ServerStarted returns when the Rex server started.
func (c Client) ServerStarted(ctx context.Context) (time.Time, error) {
	out, err := c.run(ctx, "server", "status", "--json")
	if err != nil {
		return time.Time{}, err
	}
	var status struct {
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return time.Time{}, fmt.Errorf("parse rex server status output: %w", err)
	}
	return status.StartedAt, nil
}

// App is a Rex app connected to a server. It has another ID on each server, but the same label.
type App struct {
	ID    string
	Label string
}

// Apps returns the Rex apps connected to the server.
func (c Client) Apps(ctx context.Context) ([]App, error) {
	out, err := c.run(ctx, "client", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Clients []struct {
			ClientID string `json:"client_id"`
			Info     struct {
				Kind  string `json:"kind"`
				Label string `json:"label"`
			} `json:"info"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse rex client ls output: %w", err)
	}
	var apps []App
	for _, cl := range list.Clients {
		if cl.Info.Kind == "app" {
			apps = append(apps, App{ID: cl.ClientID, Label: cl.Info.Label})
		}
	}
	return apps, nil
}

// SelectSession brings a session to the front in the app. It returns ErrRemoteControlOff if the app doesn't
// allow that.
func (c Client) SelectSession(ctx context.Context, appID, sessionID string) error {
	_, err := c.run(ctx, "-C", appID, "do", "session.select", "session_id="+sessionID)
	// Rex's exit status is the same for every failure.
	if err != nil && strings.Contains(err.Error(), "not accepting actions") {
		return ErrRemoteControlOff
	}
	return err
}

// run returns an *Error when the command fails, along with what it printed.
func (c Client) run(ctx context.Context, args ...string) ([]byte, error) {
	execFn := c.Exec
	if execFn == nil {
		execFn = defaultExec
	}
	args = c.args(args...)
	out, code, err := execFn(ctx, c.bin(), args...)
	if err != nil {
		// A process that rex wait waits on can exit with the same code, but rex then prints it.
		notFound := code == exitNotFound && len(out) == 0
		return out, &Error{Args: args, ExitCode: code, Err: err, notFound: notFound}
	}
	return out, nil
}

func (c Client) args(args ...string) []string {
	if c.Host == "" {
		return args
	}
	return append([]string{"-S", c.Host}, args...)
}

func (c Client) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "rex"
}

func defaultExec(ctx context.Context, name string, args ...string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, 0, nil
	}
	code := 1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	return out, code, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
}

// Package runner launches ephemeral krun microVMs inside named Rex sessions
// and waits for them to complete.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"
)

// Relabel chooses the SELinux mount label option Podman applies to a bind mount.
type Relabel string

const (
	// RelabelNone leaves the host path's SELinux label unchanged.
	RelabelNone Relabel = ""
	// RelabelPrivate applies :Z, giving the mount a label private to this container.
	RelabelPrivate Relabel = "Z"
	// RelabelShared applies :z, allowing multiple containers to share the mount.
	RelabelShared Relabel = "z"
)

// Mount is one host path bound into the microVM.
type Mount struct {
	// Name identifies the mount in validation errors (e.g. "question folder").
	Name      string
	HostPath  string
	GuestPath string
	ReadOnly  bool
	Relabel   Relabel
}

func (m Mount) volumeArg() string {
	var opts []string
	if m.ReadOnly {
		opts = append(opts, "ro")
	}
	if m.Relabel != RelabelNone {
		opts = append(opts, string(m.Relabel))
	}
	if len(opts) == 0 {
		return m.HostPath + ":" + m.GuestPath
	}
	return m.HostPath + ":" + m.GuestPath + ":" + strings.Join(opts, ",")
}

// RunRequest describes one ephemeral microVM execution.
type RunRequest struct {
	Label string
	Image string
	// ClearEntrypoint clears the image's entrypoint (--entrypoint "") so
	// Command runs as the executable instead of arguments to the entrypoint.
	ClearEntrypoint bool
	Command         []string
	WorkDir         string
	Network         string
	ProxyURL        string
	// MemoryMiB is the microVM's memory, the runtime's default when it's zero.
	MemoryMiB int
	// TTL is how long the run can take before its session is closed.
	TTL time.Duration
	// KeepOpen leaves the session open when the agent exits by itself.
	KeepOpen bool
	// Mounts are bound into the microVM in order, after WorkDir.
	Mounts []Mount
	// FinishDir is watched for FinishFileName to tell when the agent has
	// finished. The session is closed once it has stayed finished for
	// CloseAfter. Neither closes anything when unset. The caller also adds
	// FinishDir's mount to Mounts.
	FinishDir  string
	CloseAfter time.Duration
	// Close, when closed, closes the session at the next check, without
	// waiting for CloseAfter: the run has nothing left to do, such as once
	// its agent has asked its question. It's the host's, never the guest's.
	Close <-chan struct{}
	// ContainerName names the container, so its logs can be found after it's
	// removed, and so Run can remove it once the session is gone. Podman picks
	// a random name when it's empty, and Run then doesn't remove it.
	ContainerName string
	ExtraEnv      map[string]string
	// OnStart, when set, is called once the run's Rex session is open.
	OnStart func(sessionID, blockID string)
}

// RunResult is the outcome of a completed microVM run.
type RunResult struct {
	SessionID string `json:"sessionId"`
	BlockID   string `json:"blockId"`
	ExitCode  int    `json:"exitCode"`
	// Closed is set when the session was closed because the agent had
	// finished. ExitCode is then whatever closing it made the process return.
	Closed bool `json:"closed,omitempty"`
	// Exited is set when the agent exited by itself.
	Exited bool `json:"exited,omitempty"`
	// TimedOut is set when the run reached its TTL.
	TimedOut bool `json:"timedOut,omitempty"`
}

// ErrNotStarted is wrapped by the errors Run returns when the agent can't have
// started: the run failed before its container was started, or Podman
// couldn't start it.
var ErrNotStarted = errors.New("agent not started")

// notStartedError keeps err's message and also matches ErrNotStarted.
type notStartedError struct{ err error }

func (e notStartedError) Error() string   { return e.err.Error() }
func (e notStartedError) Unwrap() []error { return []error{ErrNotStarted, e.err} }

func notStarted(err error) error { return notStartedError{err} }

// podmanStartFailed reports whether code is one of the exit codes Podman
// returns when it couldn't run the container's command: 125 for an error of
// Podman's own, 126 when the command can't be invoked and 127 when it isn't
// found.
func podmanStartFailed(code int) bool {
	return code == 125 || code == 126 || code == 127
}

// Runner executes a RunRequest in an isolated microVM.
type Runner interface {
	Run(ctx context.Context, req RunRequest) (RunResult, error)
}

// ExecFunc executes a command and returns stdout, exit code, and any error.
type ExecFunc func(ctx context.Context, name string, args ...string) ([]byte, int, error)

// RexKrunRunner launches rootless Podman --runtime=krun containers inside a
// host Rex Server session.
type RexKrunRunner struct {
	RexBin    string
	PodmanBin string
	KrunBin   string
	Exec      ExecFunc
	// EnvDir is the folder for the files that hand a run its environment,
	// GitHub token included, so those left by a crash can be found. It's the
	// system's temporary folder when empty.
	EnvDir string
	// Poll is how often a run's finish folder and session are checked,
	// defaultPoll when zero.
	Poll time.Duration
	// Now is the clock that times the run and the wait before closing, time.Now
	// when nil.
	Now func() time.Time
}

// rexNotFound is what rex wait exits with when its block is already gone. An
// agent can exit with it too, but rex wait then prints the exit code.
const rexNotFound = 3

var errResultUnknown = errors.New("result unknown: the agent ended before hl-agentd waited on it")

// defaultPoll is how often a run is checked for being finished.
const defaultPoll = 10 * time.Second

// closeTimeout bounds the wait for rex wait to return once the session it
// waits on was closed.
const closeTimeout = 30 * time.Second

// endTimeout bounds closing a run's session and removing its container.
const endTimeout = 30 * time.Second

type rexNewResponse struct {
	SessionID      string `json:"session_id"`
	InitialWindows []struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	} `json:"initial_windows"`
}

// Run spawns a Rex session executing podman --runtime=krun and waits up to
// req.TTL for the microVM process to exit.
func (r *RexKrunRunner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if req.Label == "" {
		return RunResult{}, notStarted(errors.New("run label is required"))
	}
	if req.Image == "" {
		return RunResult{}, notStarted(errors.New("run image is required"))
	}
	if req.WorkDir != "" {
		req.WorkDir = path.Clean(req.WorkDir)
		if err := checkMountPath(req.WorkDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("work folder: %w", err))
		}
	}
	for _, m := range req.Mounts {
		name := m.Name
		if name == "" {
			name = "mount"
		}
		if err := checkMountPath(m.HostPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("%s: %w", name, err))
		}
		if err := checkMountPath(m.GuestPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("%s guest path: %w", name, err))
		}
		if m.Relabel != RelabelNone && m.Relabel != RelabelPrivate && m.Relabel != RelabelShared {
			return RunResult{}, notStarted(fmt.Errorf("%s: invalid relabel %q", name, m.Relabel))
		}
	}

	execFn := r.execFn()

	envFile, err := writeEnvFile(r.EnvDir, req.ContainerName, req.ExtraEnv)
	if err != nil {
		return RunResult{}, notStarted(err)
	}
	if envFile != "" {
		defer func() {
			// hl-agentd is stopping. Podman reads the file only once it has
			// pulled the image, and the caller finds it in EnvDir later.
			if r.EnvDir != "" && errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			os.Remove(envFile)
		}()
	}

	newArgs := r.buildNewArgs(req, envFile)
	out, code, err := execFn(ctx, r.rexBin(), newArgs...)
	if err != nil {
		err = fmt.Errorf("rex new failed (exit %d): %w", code, err)
		// A canceled rex new may have started the session before it stopped.
		if ctx.Err() == nil {
			err = notStarted(err)
		}
		return RunResult{}, err
	}

	var created rexNewResponse
	if err := json.Unmarshal(out, &created); err != nil {
		return RunResult{}, fmt.Errorf("parse rex new output: %w", err)
	}
	if created.SessionID == "" || len(created.InitialWindows) == 0 || len(created.InitialWindows[0].BlockIDs) == 0 {
		return RunResult{}, fmt.Errorf("rex new returned incomplete response: %s", string(out))
	}
	blockID := created.InitialWindows[0].BlockIDs[0]
	if req.OnStart != nil {
		req.OnStart(created.SessionID, blockID)
	}
	return r.Wait(ctx, created.SessionID, blockID, req)
}

// Wait waits up to req.TTL for the microVM process of a run that Run started,
// as Run does, even in another process. It only uses the fields of req that
// matter once a run has started.
func (r *RexKrunRunner) Wait(ctx context.Context, sessionID, blockID string, req RunRequest) (RunResult, error) {
	execFn := r.execFn()
	waitArgs := []string{"wait", "--json"}
	if req.TTL > 0 {
		waitArgs = append(waitArgs, "--for", req.TTL.String())
	}
	waitArgs = append(waitArgs, blockID)

	res := RunResult{
		SessionID: sessionID,
		BlockID:   blockID,
	}
	var out []byte
	var exitCode int
	var waitErr error
	started := r.now()
	if req.FinishDir != "" && req.CloseAfter > 0 || req.Close != nil {
		out, exitCode, res.Closed, waitErr = r.waitOrClose(ctx, execFn, waitArgs, sessionID, req)
	} else {
		out, exitCode, waitErr = execFn(ctx, r.rexBin(), waitArgs...)
	}
	res.ExitCode = exitCode
	res.Exited = !res.Closed && (waitErr == nil || hasExitCode(out))
	res.TimedOut = !res.Closed && !res.Exited &&
		(req.TTL > 0 && r.now().Sub(started) >= req.TTL || errors.Is(ctx.Err(), context.DeadlineExceeded))
	r.end(ctx, req, res)
	if res.Closed {
		return res, nil
	}
	if exitCode == rexNotFound && len(out) == 0 {
		res.ExitCode = 0
		return res, errResultUnknown
	}
	if podmanStartFailed(exitCode) {
		return res, notStarted(fmt.Errorf("container didn't start: podman exited %d", exitCode))
	}
	if waitErr != nil && exitCode == 0 {
		return res, fmt.Errorf("rex wait failed: %w", waitErr)
	}
	return res, nil
}

// hasExitCode reports whether out, which rex wait printed, has the exit code of
// a process that ended. It has none when the wait itself failed or timed out.
func hasExitCode(out []byte) bool {
	var ended struct {
		ExitCode *int `json:"exit_code"`
	}
	return json.Unmarshal(out, &ended) == nil && ended.ExitCode != nil
}

// end closes the run's session, unless KeepOpen applies, and removes its
// container. Ending a session doesn't stop its container, and an agent that
// waits for input never exits by itself.
//
// It does nothing once ctx is canceled: hl-agentd is stopping, and the agent
// may still be working.
func (r *RexKrunRunner) end(ctx context.Context, req RunRequest, res RunResult) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	log := clog.FromContext(ctx)
	// The run's own time may be up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()

	if !res.Closed && (!req.KeepOpen || res.TimedOut) {
		if err := r.CloseSession(ctx, res.SessionID); err != nil {
			log.Error("close session failed", "session", res.SessionID, "err", err)
		}
	}
	if req.ContainerName == "" {
		return
	}
	if req.KeepOpen && !res.Closed && !res.Exited && !res.TimedOut {
		// The wait failed, so the agent may still be working.
		open, err := r.SessionOpen(ctx, res.SessionID)
		if err != nil {
			log.Warn("can't tell if the session is open, leaving its container", "container", req.ContainerName, "err", err)
			return
		}
		if open {
			return
		}
	}
	if err := r.RemoveContainer(ctx, req.ContainerName); err != nil {
		log.Error("remove container failed, its microVM may still be running", "container", req.ContainerName, "err", err)
	}
}

// RemoveContainer removes the container called name and its microVM, running
// or not. One that's already gone isn't an error.
func (r *RexKrunRunner) RemoveContainer(ctx context.Context, name string) error {
	if _, _, err := r.execFn()(ctx, r.podmanBin(), "rm", "--force", "--ignore", "--time", "0", name); err != nil {
		return fmt.Errorf("podman rm failed: %w", err)
	}
	return nil
}

// Containers returns the names of the user's containers, running or not.
func (r *RexKrunRunner) Containers(ctx context.Context) ([]string, error) {
	out, _, err := r.execFn()(ctx, r.podmanBin(), "ps", "--all", "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("podman ps failed: %w", err)
	}
	return strings.Fields(string(out)), nil
}

// CloseSession closes the Rex session with the ID id. One that's already gone
// isn't an error.
func (r *RexKrunRunner) CloseSession(ctx context.Context, id string) error {
	_, _, err := r.execFn()(ctx, r.rexBin(), "kill", id)
	if err == nil {
		return nil
	}
	err = fmt.Errorf("rex kill failed: %w", err)
	open, openErr := r.SessionOpen(ctx, id)
	if openErr != nil {
		return errors.Join(err, openErr)
	}
	if open {
		return err
	}
	return nil
}

// SessionOpen reports whether the Rex session with the ID id is open.
func (r *RexKrunRunner) SessionOpen(ctx context.Context, id string) (bool, error) {
	out, _, err := r.execFn()(ctx, r.rexBin(), "ls", "--json")
	if err != nil {
		return false, fmt.Errorf("rex ls failed: %w", err)
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return false, fmt.Errorf("parse rex ls output: %w", err)
	}
	for _, s := range list.Sessions {
		if s.SessionID == id {
			return true, nil
		}
	}
	return false, nil
}

// SessionAlive reports whether the Rex session with the ID id, opened at
// opened, is open and still runs what it was started with. Rex reopens its
// sessions when it restarts, without their processes.
func (r *RexKrunRunner) SessionAlive(ctx context.Context, id string, opened time.Time) (bool, error) {
	open, err := r.SessionOpen(ctx, id)
	if err != nil || !open {
		return false, err
	}
	out, _, err := r.execFn()(ctx, r.rexBin(), "server", "status", "--json")
	if err != nil {
		return false, fmt.Errorf("rex server status failed: %w", err)
	}
	var status struct {
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return false, fmt.Errorf("parse rex server status output: %w", err)
	}
	return !status.StartedAt.After(opened), nil
}

// waitOrClose runs rex wait, and closes the session once the agent has stayed
// finished for req.CloseAfter, or once req.Close is closed. out is what rex
// wait printed, and closed reports whether it closed the session.
//
// Clients attached to the session don't keep it open: the Rex app attaches to
// every session on a server, whether or not anyone is looking at it. A person
// who sends the agent a prompt starts it working again, which restarts the
// wait; text typed but not sent is lost when the session closes.
func (r *RexKrunRunner) waitOrClose(ctx context.Context, execFn ExecFunc, waitArgs []string, sessionID string, req RunRequest) (out []byte, exitCode int, closed bool, err error) {
	type waited struct {
		out  []byte
		code int
		err  error
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan waited, 1)
	go func() {
		out, code, err := execFn(waitCtx, r.rexBin(), waitArgs...)
		done <- waited{out, code, err}
	}()

	poll := r.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	var watch *finishWatch
	if req.FinishDir != "" && req.CloseAfter > 0 {
		watch = &finishWatch{dir: req.FinishDir, wait: req.CloseAfter}
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case w := <-done:
			return w.out, w.code, false, w.err
		case <-ticker.C:
		}
		if !closeNow(req.Close) && (watch == nil || !watch.due(r.now())) {
			continue
		}
		if _, code, err := execFn(ctx, r.rexBin(), "kill", sessionID); err != nil {
			// The process may have just exited and taken the session along.
			select {
			case w := <-done:
				return w.out, w.code, false, w.err
			default:
			}
			return nil, code, false, fmt.Errorf("close finished session: %w", err)
		}
		select {
		case w := <-done:
			return w.out, w.code, true, nil
		case <-time.After(closeTimeout):
			return nil, 0, true, nil
		}
	}
}

// closeNow reports whether c is closed. A nil c never is.
func closeNow(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// buildNewArgs builds the rex new argv. envFile, when non-empty, is passed to
// podman via --env-file so secrets never appear on the command line.
func (r *RexKrunRunner) buildNewArgs(req RunRequest, envFile string) []string {
	args := []string{"new", req.Label, "--shell=none", "--json"}
	if req.KeepOpen {
		args = append(args, "--keep-open")
	}
	args = append(args, "--", r.podmanBin(), "run", "--rm", "-it", "--pull=newer", "--runtime", r.krunBin(), "-e", "IS_SANDBOX=1")
	if req.ContainerName != "" {
		args = append(args, "--name", req.ContainerName)
	}

	if req.MemoryMiB > 0 {
		// Not --memory, which also limits the host process that holds the microVM, so a full one could be killed.
		args = append(args, "--annotation", fmt.Sprintf("krun.ram_mib=%d", req.MemoryMiB))
	}
	if req.Network != "" {
		args = append(args, "--network", req.Network)
	}
	if req.ProxyURL != "" {
		args = append(args,
			"-e", "HTTP_PROXY="+req.ProxyURL,
			"-e", "http_proxy="+req.ProxyURL,
			"-e", "HTTPS_PROXY="+req.ProxyURL,
			"-e", "https_proxy="+req.ProxyURL,
			"-e", "NO_PROXY=localhost,127.0.0.1",
			"-e", "no_proxy=localhost,127.0.0.1",
		)
	}
	if req.WorkDir != "" {
		args = append(args, "-v", req.WorkDir+":/work:Z")
	}
	for _, m := range req.Mounts {
		args = append(args, "-v", m.volumeArg())
	}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	if req.ClearEntrypoint {
		args = append(args, "--entrypoint", "")
	}

	args = append(args, req.Image)
	args = append(args, req.Command...)
	return args
}

// checkMountPath rejects a path that podman's -v syntax can't carry as is.
func checkMountPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return fmt.Errorf("%q is not a clean absolute path", p)
	}
	if strings.ContainsAny(p, ":,\n") {
		return fmt.Errorf("%q contains a colon, comma or newline", p)
	}
	return nil
}

// writeEnvFile writes env to a new 0600 file in dir, or in the system's
// temporary folder when dir is empty, and returns its path, or "" when env is
// empty. The file's name starts with the container's, so it can be told whose
// it is. The caller must remove the file.
func writeEnvFile(dir, container string, env map[string]string) (string, error) {
	if len(env) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(env))
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\n\r") {
			return "", fmt.Errorf("invalid env var name %q", k)
		}
		if strings.ContainsAny(v, "\n\r") {
			return "", fmt.Errorf("env var %s: multi-line values are not supported", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create env folder: %w", err)
		}
	}
	if container == "" {
		container = "hl-agents-env"
	}
	f, err := os.CreateTemp(dir, container+"-*")
	if err != nil {
		return "", fmt.Errorf("create env file: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", fmt.Errorf("chmod env file: %w", err)
	}
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + env[k] + "\n")
	}
	_, werr := f.WriteString(b.String())
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("write env file: %w", errors.Join(werr, cerr))
	}
	return f.Name(), nil
}

func (r *RexKrunRunner) execFn() ExecFunc {
	if r.Exec != nil {
		return r.Exec
	}
	return defaultExec
}

func (r *RexKrunRunner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *RexKrunRunner) rexBin() string {
	if r.RexBin != "" {
		return r.RexBin
	}
	return "/usr/local/bin/rex"
}

func (r *RexKrunRunner) podmanBin() string {
	if r.PodmanBin != "" {
		return r.PodmanBin
	}
	return "/usr/bin/podman"
}

func (r *RexKrunRunner) krunBin() string {
	if r.KrunBin != "" {
		return r.KrunBin
	}
	return "/usr/bin/krun"
}

func defaultExec(ctx context.Context, name string, args ...string) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), exitErr.ExitCode(), fmt.Errorf("%w: %s", err, stderr.String())
	}
	return stdout.Bytes(), 1, err
}

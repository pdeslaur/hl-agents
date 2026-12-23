// Package runner launches ephemeral krun microVMs inside named Rex sessions
// and waits for them to complete.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/rex"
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
	// Group is the session to share with other runs. The run gets one of its own, named after Label, when it's nil.
	Group *Group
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
	// TTL is how long the run can take before its tab is closed.
	TTL time.Duration
	// KeepOpen is how long the tab stays open once the agent has finished.
	// When the agent exits by itself, the caller has to close it then.
	KeepOpen time.Duration
	// Mounts are bound into the microVM in order, after WorkDir.
	Mounts []Mount
	// FinishDir is watched for FinishFileName to tell when an agent that
	// doesn't exit has finished. Such a tab is never closed when it's
	// unset. The caller also adds its mount to Mounts.
	FinishDir string
	// Close, when closed, closes the tab at the next check, without
	// waiting for KeepOpen: the run has nothing left to do, such as once
	// its agent has asked its question. It's the host's, never the guest's.
	Close <-chan struct{}
	// ContainerName names the container, so its logs can be found after it's
	// removed, and so Run can remove it once the tab is gone. Podman picks
	// a random name when it's empty, and Run then doesn't remove it.
	ContainerName string
	ExtraEnv      map[string]string
	// OnStart, when set, is called once the run's tab is open.
	OnStart func(Tab)
}

// RunResult is the outcome of a completed microVM run.
type RunResult struct {
	SessionID string `json:"sessionId"`
	WindowID  string `json:"windowId,omitempty"`
	BlockID   string `json:"blockId"`
	ExitCode  int    `json:"exitCode"`
	// Closed is set when the tab was closed because the agent had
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
	// GroupsFile keeps which session each group has. Every run gets a session of its own when it's empty.
	GroupsFile string
	// Overview returns the command that shows the runs of the group with this key, for the first tab of a session
	// that runs share. Sessions have no such tab when it's nil.
	Overview func(key string) []string
	// Poll is how often a run's finish folder and tab are checked,
	// defaultPoll when zero.
	Poll time.Duration

	// groups is held while a tab or session of a group opens or closes.
	groups sync.Mutex
}

var errResultUnknown = errors.New("result unknown: the agent ended before hl-agentd waited on it")

// defaultPoll is how often a run is checked for being finished.
const defaultPoll = 10 * time.Second

// closeTimeout bounds the wait for rex wait to return once the tab it
// waits on was closed.
const closeTimeout = 30 * time.Second

// endTimeout bounds closing a run's tab and removing its container.
const endTimeout = 30 * time.Second

// Run opens a Rex tab executing podman --runtime=krun and waits up to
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

	tab, err := r.openTab(ctx, req, r.podmanCommand(req, envFile))
	var failed *rex.Error
	if errors.As(err, &failed) {
		err = fmt.Errorf("rex new failed (exit %d): %w", failed.ExitCode, failed.Err)
		// A canceled rex new may have started the session before it stopped.
		if ctx.Err() == nil {
			err = notStarted(err)
		}
		return RunResult{}, err
	}
	if err != nil {
		return RunResult{}, err
	}
	if req.OnStart != nil {
		req.OnStart(tab)
	}
	return r.Wait(ctx, tab, req)
}

// Wait waits up to req.TTL for the microVM process of a run that Run started,
// as Run does, even in another process. It only uses the fields of req that
// matter once a run has started.
func (r *RexKrunRunner) Wait(ctx context.Context, tab Tab, req RunRequest) (RunResult, error) {
	res := RunResult{
		SessionID: tab.SessionID,
		WindowID:  tab.WindowID,
		BlockID:   tab.BlockID,
	}
	var waitErr error
	started := time.Now()
	if req.FinishDir != "" || req.Close != nil {
		res.Closed, waitErr = r.waitOrClose(ctx, tab, req)
	} else {
		waitErr = r.rex().Wait(ctx, tab.BlockID, req.TTL)
	}
	res.ExitCode = rex.ExitCode(waitErr)
	res.Exited = !res.Closed && rex.Exited(waitErr)
	res.TimedOut = !res.Closed && !res.Exited &&
		(req.TTL > 0 && time.Since(started) >= req.TTL || errors.Is(ctx.Err(), context.DeadlineExceeded))
	r.end(ctx, tab, req, res)
	if res.Closed {
		return res, nil
	}
	if errors.Is(waitErr, rex.ErrNotFound) {
		res.ExitCode = 0
		return res, errResultUnknown
	}
	if podmanStartFailed(res.ExitCode) {
		return res, notStarted(fmt.Errorf("container didn't start: podman exited %d", res.ExitCode))
	}
	if waitErr != nil && res.ExitCode == 0 {
		return res, rexFailed("wait", waitErr)
	}
	return res, nil
}

// end closes the run's tab, unless KeepOpen applies, and removes its
// container. Closing a tab doesn't stop its container, and an agent that
// waits for input never exits by itself.
//
// It does nothing once ctx is canceled: hl-agentd is stopping, and the agent
// may still be working.
func (r *RexKrunRunner) end(ctx context.Context, tab Tab, req RunRequest, res RunResult) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	log := clog.FromContext(ctx)
	// The run's own time may be up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()

	if !res.Closed && (req.KeepOpen <= 0 || res.TimedOut) {
		if err := r.CloseTab(ctx, tab); err != nil {
			log.Error("close tab failed", "session", tab.SessionID, "window", tab.WindowID, "err", err)
		}
	}
	if req.ContainerName == "" {
		return
	}
	if req.KeepOpen > 0 && !res.Closed && !res.Exited && !res.TimedOut {
		// The wait failed, so the agent may still be working.
		open, err := r.TabOpen(ctx, tab)
		if err != nil {
			log.Warn("can't tell if the tab is open, leaving its container", "container", req.ContainerName, "err", err)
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
	err := r.rex().Kill(ctx, id)
	if err == nil {
		return nil
	}
	err = rexFailed("kill", err)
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
	open, err := r.rex().Sessions(ctx)
	if err != nil {
		return false, rexFailed("ls", err)
	}
	return slices.Contains(open, id), nil
}

// SessionAlive reports whether the Rex session with the ID id, opened at
// opened, is open and still runs what it was started with. Rex reopens its
// sessions when it restarts, without their processes.
func (r *RexKrunRunner) SessionAlive(ctx context.Context, id string, opened time.Time) (bool, error) {
	open, err := r.SessionOpen(ctx, id)
	if err != nil || !open {
		return false, err
	}
	started, err := r.rex().ServerStarted(ctx)
	if err != nil {
		return false, rexFailed("server status", err)
	}
	return !started.After(opened), nil
}

// rexFailed describes a failed rex command without its arguments.
func rexFailed(command string, err error) error {
	var failed *rex.Error
	if errors.As(err, &failed) {
		return fmt.Errorf("rex %s failed: %w", command, failed.Err)
	}
	return err
}

// waitOrClose waits for the block's process, and closes the tab once the
// agent has stayed finished for req.KeepOpen, or once req.Close is closed.
// closed reports whether it closed the tab.
//
// Clients attached to the session don't keep it open: the Rex app attaches to
// every session on a server, whether or not anyone is looking at it. A person
// who sends the agent a prompt starts it working again, which restarts the
// wait; text typed but not sent is lost when the tab closes.
func (r *RexKrunRunner) waitOrClose(ctx context.Context, tab Tab, req RunRequest) (closed bool, err error) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.rex().Wait(waitCtx, tab.BlockID, req.TTL) }()

	poll := r.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	var watch *finishWatch
	if req.FinishDir != "" {
		watch = &finishWatch{dir: req.FinishDir, wait: req.KeepOpen}
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return false, err
		case <-ticker.C:
		}
		if !closeNow(req.Close) && (watch == nil || !watch.due(time.Now())) {
			continue
		}
		if err := r.CloseTab(ctx, tab); err != nil {
			// The process may have just exited and taken the tab along.
			select {
			case err := <-done:
				return false, err
			default:
			}
			return false, fmt.Errorf("close finished tab: %w", err)
		}
		select {
		case err := <-done:
			return true, err
		case <-time.After(closeTimeout):
			return true, nil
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

// podmanCommand builds the podman argv. envFile, when non-empty, is passed to
// podman via --env-file so secrets never appear on the command line.
func (r *RexKrunRunner) podmanCommand(req RunRequest, envFile string) []string {
	args := []string{r.podmanBin(), "run", "--rm", "-it", "--pull=newer", "--runtime", r.krunBin(), "-e", "IS_SANDBOX=1"}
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

func (r *RexKrunRunner) rex() rex.Client {
	return rex.Client{Bin: r.rexBin(), Exec: r.execFn()}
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

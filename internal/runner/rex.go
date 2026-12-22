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

	"github.com/pdeslaur/hl-agents/internal/findings"
	"github.com/pdeslaur/hl-agents/internal/finish"
	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/usage"
)

// OAuthMount specifies a host credential file mounted read-only into the guest.
type OAuthMount struct {
	HostPath  string
	GuestPath string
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
	TTL             time.Duration
	KeepOpen        bool
	OAuth           *OAuthMount
	// UsageDir is mounted at usage.GuestDir for the agent to report its usage.
	UsageDir string
	// QuestionDir is mounted at question.GuestDir for the agent to write its
	// question to, and its path in the guest is set as question.EnvVar.
	QuestionDir string
	// FindingsDir is mounted at findings.GuestDir for an audit agent to read
	// prior.json and write its findings to, and its path in the guest is set
	// as findings.EnvVar.
	FindingsDir string
	// ToolBinary is mounted read-only at question.ToolBinary, to serve the
	// question tool in the guest.
	ToolBinary string
	// FinishDir is mounted at finish.GuestDir for the agent's CLI to report
	// that it's finished. The session is closed once it has stayed finished
	// for CloseAfter. Neither closes anything when unset.
	FinishDir  string
	CloseAfter time.Duration
	// Close, when closed, closes the session at the next check, without
	// waiting for CloseAfter: the run has nothing left to do, such as once
	// its agent has asked its question. It's the host's, never the guest's.
	Close <-chan struct{}
	// Transcripts mounts the run's own transcript folder read-write.
	Transcripts *TranscriptMount
	// Skills mounts each skill's folder read-only.
	Skills []SkillMount
	// Files mounts each host file read-only at its guest path.
	Files []FileMount
	// ContainerName names the container, so its logs can be found after it's
	// removed, and so Run can remove it once the session is gone. Podman picks
	// a random name when it's empty, and Run then doesn't remove it.
	ContainerName string
	ExtraEnv      map[string]string
	// OnStart, when set, is called once the run's Rex session is open.
	OnStart func(sessionID, blockID string)
}

// TranscriptMount mounts a host folder at the path the agent writes its
// session transcripts to.
type TranscriptMount struct {
	HostDir   string
	GuestPath string
}

// SkillMount mounts the host folder of one skill read-only at GuestPath.
type SkillMount struct {
	HostDir   string
	GuestPath string
}

// FileMount mounts a host file read-only at GuestPath.
type FileMount struct {
	HostPath  string
	GuestPath string
}

// RunResult is the outcome of a completed microVM run.
type RunResult struct {
	SessionID string `json:"sessionId"`
	BlockID   string `json:"blockId"`
	ExitCode  int    `json:"exitCode"`
	// Closed is set when the session was closed because the agent had
	// finished. ExitCode is then whatever closing it made the process return.
	Closed bool `json:"closed,omitempty"`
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
	// Poll is how often a run's finish folder and session are checked,
	// defaultPoll when zero.
	Poll time.Duration
	// Now is the clock that times the wait before closing, time.Now when nil.
	Now func() time.Time
}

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
	if req.QuestionDir != "" {
		if err := checkMountPath(req.QuestionDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("question folder: %w", err))
		}
	}
	if req.FindingsDir != "" {
		if err := checkMountPath(req.FindingsDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("findings folder: %w", err))
		}
	}
	if req.ToolBinary != "" {
		if err := checkMountPath(req.ToolBinary); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("question tool: %w", err))
		}
	}
	if req.FinishDir != "" {
		if err := checkMountPath(req.FinishDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("finish folder: %w", err))
		}
	}
	if t := req.Transcripts; t != nil {
		if err := checkMountPath(t.HostDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("transcript folder: %w", err))
		}
		if err := checkMountPath(t.GuestPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("transcript guest path: %w", err))
		}
	}

	for _, s := range req.Skills {
		if err := checkMountPath(s.HostDir); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("skill folder: %w", err))
		}
		if err := checkMountPath(s.GuestPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("skill guest path: %w", err))
		}
	}
	for _, f := range req.Files {
		if err := checkMountPath(f.HostPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("file host path: %w", err))
		}
		if err := checkMountPath(f.GuestPath); err != nil {
			return RunResult{}, notStarted(fmt.Errorf("file guest path: %w", err))
		}
	}

	execFn := r.Exec
	if execFn == nil {
		execFn = defaultExec
	}

	envFile, err := writeEnvFile(req.ExtraEnv)
	if err != nil {
		return RunResult{}, notStarted(err)
	}
	if envFile != "" {
		defer os.Remove(envFile)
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

	waitArgs := []string{"wait", "--json"}
	if req.TTL > 0 {
		waitArgs = append(waitArgs, "--for", req.TTL.String())
	}
	waitArgs = append(waitArgs, blockID)

	res := RunResult{
		SessionID: created.SessionID,
		BlockID:   blockID,
	}
	var exitCode int
	var waitErr error
	if req.FinishDir != "" && req.CloseAfter > 0 || req.Close != nil {
		exitCode, res.Closed, waitErr = r.waitOrClose(ctx, execFn, waitArgs, created.SessionID, req)
	} else {
		_, exitCode, waitErr = execFn(ctx, r.rexBin(), waitArgs...)
	}
	res.ExitCode = exitCode
	r.end(ctx, execFn, req, res)
	if res.Closed {
		return res, nil
	}
	if podmanStartFailed(exitCode) {
		return res, notStarted(fmt.Errorf("container didn't start: podman exited %d", exitCode))
	}
	if waitErr != nil && exitCode == 0 {
		return res, fmt.Errorf("rex wait failed: %w", waitErr)
	}
	return res, nil
}

// end closes the run's session, unless it stays open, and removes the
// container of a session that's gone. Ending a session doesn't stop its
// container, and an agent that waits for input never exits by itself.
//
// It does nothing once ctx is canceled: hl-agentd is stopping, and the agent
// may still be working.
func (r *RexKrunRunner) end(ctx context.Context, execFn ExecFunc, req RunRequest, res RunResult) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	log := clog.FromContext(ctx)
	// The run's own time may be up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()

	if !res.Closed && !req.KeepOpen {
		_, _, _ = execFn(ctx, r.rexBin(), "kill", res.SessionID) // may already be gone
	}
	if req.ContainerName == "" {
		return
	}
	if !res.Closed && req.KeepOpen {
		open, err := r.SessionOpen(ctx, res.SessionID)
		if err != nil {
			log.Warn("can't tell if the session is open, leaving its container", "container", req.ContainerName, "err", err)
			return
		}
		if open {
			return
		}
	}
	if _, _, err := execFn(ctx, r.podmanBin(), "rm", "--force", "--ignore", "--time", "0", req.ContainerName); err != nil {
		log.Error("remove container failed, its microVM may still be running", "container", req.ContainerName, "err", err)
	}
}

// SessionOpen reports whether the Rex session with the ID id is open.
func (r *RexKrunRunner) SessionOpen(ctx context.Context, id string) (bool, error) {
	execFn := r.Exec
	if execFn == nil {
		execFn = defaultExec
	}
	out, _, err := execFn(ctx, r.rexBin(), "ls", "--json")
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

// waitOrClose runs rex wait, and closes the session once the agent has stayed
// finished for req.CloseAfter, or once req.Close is closed. closed reports
// whether it did.
//
// Clients attached to the session don't keep it open: the Rex app attaches to
// every session on a server, whether or not anyone is looking at it. A person
// who sends the agent a prompt starts it working again, which restarts the
// wait; text typed but not sent is lost when the session closes.
func (r *RexKrunRunner) waitOrClose(ctx context.Context, execFn ExecFunc, waitArgs []string, sessionID string, req RunRequest) (exitCode int, closed bool, err error) {
	type waited struct {
		code int
		err  error
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan waited, 1)
	go func() {
		_, code, err := execFn(waitCtx, r.rexBin(), waitArgs...)
		done <- waited{code, err}
	}()

	now := r.Now
	if now == nil {
		now = time.Now
	}
	poll := r.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	var watch *finish.Watch
	if req.FinishDir != "" && req.CloseAfter > 0 {
		watch = &finish.Watch{Dir: req.FinishDir, Wait: req.CloseAfter}
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case w := <-done:
			return w.code, false, w.err
		case <-ticker.C:
		}
		if !closeNow(req.Close) && (watch == nil || !watch.Due(now())) {
			continue
		}
		if _, code, err := execFn(ctx, r.rexBin(), "kill", sessionID); err != nil {
			// The process may have just exited and taken the session along.
			select {
			case w := <-done:
				return w.code, false, w.err
			default:
			}
			return code, false, fmt.Errorf("close finished session: %w", err)
		}
		select {
		case w := <-done:
			return w.code, true, nil
		case <-time.After(closeTimeout):
			return 0, true, nil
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
	if req.OAuth != nil && req.OAuth.HostPath != "" && req.OAuth.GuestPath != "" {
		// Shared label: microVMs of the same agent mount the file at the
		// same time, so a private one would be taken from under the others.
		args = append(args, "-v", fmt.Sprintf("%s:%s:ro,z", req.OAuth.HostPath, req.OAuth.GuestPath))
	}
	if req.UsageDir != "" {
		args = append(args, "-v", req.UsageDir+":"+usage.GuestDir+":z")
	}
	if req.QuestionDir != "" {
		args = append(args, "-v", req.QuestionDir+":"+question.GuestDir+":Z", "-e", question.EnvVar+"="+question.GuestFile)
	}
	if req.FindingsDir != "" {
		args = append(args, "-v", req.FindingsDir+":"+findings.GuestDir+":Z", "-e", findings.EnvVar+"="+findings.GuestFile)
	}
	if req.ToolBinary != "" {
		// Not relabeled: it's hl-agentd's own binary, and other runs mount it
		// at the same time.
		args = append(args, "-v", req.ToolBinary+":"+question.ToolBinary+":ro")
	}
	if req.FinishDir != "" {
		args = append(args, "-v", req.FinishDir+":"+finish.GuestDir+":Z")
	}
	if t := req.Transcripts; t != nil {
		// Z gives the folder a label private to this container.
		args = append(args, "-v", t.HostDir+":"+t.GuestPath+":Z")
	}
	for _, s := range req.Skills {
		// Read-only, so the agent can't change its own skills.
		args = append(args, "-v", s.HostDir+":"+s.GuestPath+":ro,Z")
	}
	for _, f := range req.Files {
		// Read-only, private to this container.
		args = append(args, "-v", f.HostPath+":"+f.GuestPath+":ro,Z")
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

// writeEnvFile writes env to a new 0600 temp file and returns its path, or ""
// when env is empty. The caller must remove the file.
func writeEnvFile(env map[string]string) (string, error) {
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

	f, err := os.CreateTemp("", "hl-agents-env-*")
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

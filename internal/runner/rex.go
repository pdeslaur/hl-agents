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
	Label    string
	Image    string
	Command  []string
	WorkDir  string
	Network  string
	ProxyURL string
	TTL      time.Duration
	KeepOpen bool
	OAuth    *OAuthMount
	// UsageDir is mounted at usage.GuestDir for the agent to report its usage.
	UsageDir string
	// QuestionDir is mounted at question.GuestDir for the agent to write its
	// question to, and its path in the guest is set as question.EnvVar.
	QuestionDir string
	// Transcripts mounts the run's own transcript folder read-write.
	Transcripts *TranscriptMount
	// ContainerName names the container, so its logs can be found after it's
	// removed. Podman picks a random name when it's empty.
	ContainerName string
	ExtraEnv      map[string]string
}

// TranscriptMount mounts a host folder at the path the agent writes its
// session transcripts to.
type TranscriptMount struct {
	HostDir   string
	GuestPath string
}

// RunResult is the outcome of a completed microVM run.
type RunResult struct {
	SessionID string `json:"sessionId"`
	BlockID   string `json:"blockId"`
	ExitCode  int    `json:"exitCode"`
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
}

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
		return RunResult{}, errors.New("run label is required")
	}
	if req.Image == "" {
		return RunResult{}, errors.New("run image is required")
	}
	if req.QuestionDir != "" {
		if err := checkMountPath(req.QuestionDir); err != nil {
			return RunResult{}, fmt.Errorf("question folder: %w", err)
		}
	}
	if t := req.Transcripts; t != nil {
		if err := checkMountPath(t.HostDir); err != nil {
			return RunResult{}, fmt.Errorf("transcript folder: %w", err)
		}
		if err := checkMountPath(t.GuestPath); err != nil {
			return RunResult{}, fmt.Errorf("transcript guest path: %w", err)
		}
	}

	execFn := r.Exec
	if execFn == nil {
		execFn = defaultExec
	}

	envFile, err := writeEnvFile(req.ExtraEnv)
	if err != nil {
		return RunResult{}, err
	}
	if envFile != "" {
		defer os.Remove(envFile)
	}

	newArgs := r.buildNewArgs(req, envFile)
	out, code, err := execFn(ctx, r.rexBin(), newArgs...)
	if err != nil {
		return RunResult{}, fmt.Errorf("rex new failed (exit %d): %w", code, err)
	}

	var created rexNewResponse
	if err := json.Unmarshal(out, &created); err != nil {
		return RunResult{}, fmt.Errorf("parse rex new output: %w", err)
	}
	if created.SessionID == "" || len(created.InitialWindows) == 0 || len(created.InitialWindows[0].BlockIDs) == 0 {
		return RunResult{}, fmt.Errorf("rex new returned incomplete response: %s", string(out))
	}
	blockID := created.InitialWindows[0].BlockIDs[0]

	waitArgs := []string{"wait", "--json"}
	if req.TTL > 0 {
		waitArgs = append(waitArgs, "--for", req.TTL.String())
	}
	waitArgs = append(waitArgs, blockID)

	_, exitCode, waitErr := execFn(ctx, r.rexBin(), waitArgs...)
	res := RunResult{
		SessionID: created.SessionID,
		BlockID:   blockID,
		ExitCode:  exitCode,
	}
	if waitErr != nil && exitCode == 0 {
		return res, fmt.Errorf("rex wait failed: %w", waitErr)
	}
	return res, nil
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
		args = append(args, "-v", fmt.Sprintf("%s:%s:ro,Z", req.OAuth.HostPath, req.OAuth.GuestPath))
	}
	if req.UsageDir != "" {
		args = append(args, "-v", req.UsageDir+":"+usage.GuestDir+":z")
	}
	if req.QuestionDir != "" {
		args = append(args, "-v", req.QuestionDir+":"+question.GuestDir+":Z", "-e", question.EnvVar+"="+question.GuestFile)
	}
	if t := req.Transcripts; t != nil {
		// Z gives the folder a label private to this container.
		args = append(args, "-v", t.HostDir+":"+t.GuestPath+":Z")
	}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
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

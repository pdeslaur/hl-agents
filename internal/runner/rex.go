// Package runner launches ephemeral krun microVMs inside named Rex sessions
// and waits for them to complete.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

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
	ExtraEnv map[string]string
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

	execFn := r.Exec
	if execFn == nil {
		execFn = defaultExec
	}

	newArgs := r.buildNewArgs(req)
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

func (r *RexKrunRunner) buildNewArgs(req RunRequest) []string {
	args := []string{"new", req.Label, "--shell=none", "--json"}
	if req.KeepOpen {
		args = append(args, "--keep-open")
	}
	args = append(args, "--", r.podmanBin(), "run", "--rm", "-it", "--pull=newer", "--runtime", r.krunBin(), "-e", "IS_SANDBOX=1")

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
	for k, v := range req.ExtraEnv {
		args = append(args, "-e", k+"="+v)
	}

	args = append(args, req.Image)
	args = append(args, req.Command...)
	return args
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

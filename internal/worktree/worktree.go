// Package worktree manages isolated git worktrees for agent microVM runs.
package worktree

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Manager maintains bare mirror clones under Root/_repos and creates ephemeral
// per-run worktrees under Root/<label>.
type Manager struct {
	Root     string
	GitBin   string
	BaseURL  string // defaults to "https://github.com"
}

// Prepare ensures the bare mirror for repo ("owner/name") is up to date and
// checks out a fresh branch "agent/<label>" in Root/<label>.
// When token is non-empty, it is sent as HTTP Basic auth for remote clone/fetch
// operations via environment config so it is never persisted in .git/config.
// It returns the worktree path and a cleanup function.
func (m *Manager) Prepare(ctx context.Context, repo, label, token string) (string, func() error, error) {
	if err := validateRepo(repo); err != nil {
		return "", nil, err
	}
	if label == "" || strings.ContainsAny(label, "/\\ ") {
		return "", nil, fmt.Errorf("invalid worktree label %q", label)
	}

	authEnv := m.authEnv(token)
	mirrorDir := filepath.Join(m.Root, "_repos", repo+".git")
	if _, err := os.Stat(mirrorDir); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(mirrorDir), 0o750); err != nil {
			return "", nil, fmt.Errorf("create mirror parent dir: %w", err)
		}
		if err := m.git(ctx, "", authEnv, "clone", "--bare", m.repoURL(repo), mirrorDir); err != nil {
			return "", nil, fmt.Errorf("clone mirror %s: %w", repo, err)
		}
	} else if err != nil {
		return "", nil, fmt.Errorf("stat mirror %s: %w", mirrorDir, err)
	} else {
		if err := m.git(ctx, mirrorDir, authEnv, "fetch", "--prune", "origin", "+refs/heads/*:refs/heads/*"); err != nil {
			return "", nil, fmt.Errorf("fetch mirror %s: %w", repo, err)
		}
	}

	wtPath := filepath.Join(m.Root, label)
	branch := "agent/" + label
	// Clone locally into a self-contained .git directory so the guest microVM
	// does not depend on host-side worktree pointer paths outside /work.
	if err := m.git(ctx, "", nil, "clone", "--no-hardlinks", mirrorDir, wtPath); err != nil {
		return "", nil, fmt.Errorf("clone worktree %s: %w", wtPath, err)
	}
	if err := m.git(ctx, wtPath, nil, "remote", "set-url", "origin", m.repoURL(repo)); err != nil {
		_ = os.RemoveAll(wtPath)
		return "", nil, fmt.Errorf("set origin url %s: %w", wtPath, err)
	}
	if err := m.git(ctx, wtPath, nil, "checkout", "-B", branch); err != nil {
		_ = os.RemoveAll(wtPath)
		return "", nil, fmt.Errorf("checkout branch %s: %w", branch, err)
	}

	cleanup := func() error {
		return os.RemoveAll(wtPath)
	}
	return wtPath, cleanup, nil
}

func (m *Manager) baseURL() string {
	base := strings.TrimRight(m.BaseURL, "/")
	if base == "" {
		base = "https://github.com"
	}
	return base
}

func (m *Manager) repoURL(repo string) string {
	return m.baseURL() + "/" + repo + ".git"
}

func (m *Manager) authEnv(token string) []string {
	if token == "" {
		return nil
	}
	creds := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http." + m.baseURL() + "/.extraheader",
		"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic " + creds,
	}
}

func (m *Manager) git(ctx context.Context, dir string, extraEnv []string, args ...string) error {
	bin := m.GitBin
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func validateRepo(repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.Contains(repo, "..") {
		return fmt.Errorf("invalid repo %q (expected owner/name)", repo)
	}
	return nil
}

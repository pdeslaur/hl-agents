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
	"sync"
)

const mirrorsDir = "_repos"

// Manager keeps bare mirrors under Root/_repos and creates per-run worktrees under Root/<agent>/<label>, so
// agents working on the same label never share one.
type Manager struct {
	Root    string
	GitBin  string
	BaseURL string // defaults to "https://github.com"

	mu sync.Mutex
	// active holds the worktrees of this process's runs. Any other on disk was left by an interrupted run.
	active map[string]bool
	// mirrorLocks has a lock per mirror path.
	mirrorLocks map[string]chan struct{}
}

// Prepare updates the mirror of repo ("owner/name"), checks out a fresh branch agent/<label>, and returns the
// worktree path and a cleanup function. It replaces a worktree left by an earlier run, and fails when a run of
// this process holds it. git gets token through its environment, so it's never persisted in .git/config.
func (m *Manager) Prepare(ctx context.Context, repo, agent, label, token string) (string, func() error, error) {
	return m.prepareForBranch(ctx, repo, agent, label, "", token)
}

// PrepareBranch is like Prepare, but checks out the existing remote branch. It fails when branch is invalid or
// doesn't exist on the remote.
func (m *Manager) PrepareBranch(ctx context.Context, repo, agent, label, branch, token string) (string, func() error, error) {
	if err := m.validateBranch(ctx, branch); err != nil {
		return "", nil, err
	}
	return m.prepareForBranch(ctx, repo, agent, label, branch, token)
}

func (m *Manager) prepareForBranch(ctx context.Context, repo, agent, label, existingBranch, token string) (string, func() error, error) {
	if err := validateRepo(repo); err != nil {
		return "", nil, err
	}
	wtPath, err := m.path(agent, label)
	if err != nil {
		return "", nil, err
	}
	if err := m.claim(wtPath); err != nil {
		return "", nil, err
	}
	wt, cleanup, err := m.prepare(ctx, repo, label, existingBranch, token, wtPath)
	if err != nil {
		m.Release(wtPath)
		return "", nil, err
	}
	return wt, cleanup, nil
}

func (m *Manager) claim(wtPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[wtPath] {
		return fmt.Errorf("worktree %s is in use by another run", wtPath)
	}
	if m.active == nil {
		m.active = map[string]bool{}
	}
	m.active[wtPath] = true
	return nil
}

// Reuse claims the worktree that an earlier run left, as it is. Call Release once the run is over.
// It never runs git in it, since the agent can have changed its config.
func (m *Manager) Reuse(agent, label string) (string, error) {
	wtPath, err := m.path(agent, label)
	if err != nil {
		return "", err
	}
	if err := m.claim(wtPath); err != nil {
		return "", err
	}
	if st, err := os.Lstat(wtPath); err != nil || !st.IsDir() {
		m.Release(wtPath)
		return "", fmt.Errorf("worktree %s is gone", wtPath)
	}
	return wtPath, nil
}

// Remove deletes the worktree of agent on label, unless a run holds it.
func (m *Manager) Remove(agent, label string) error {
	wtPath, err := m.path(agent, label)
	if err != nil {
		return err
	}
	if err := m.claim(wtPath); err != nil {
		return err
	}
	defer m.Release(wtPath)
	return os.RemoveAll(wtPath)
}

func (m *Manager) path(agent, label string) (string, error) {
	if !validName(agent) || agent == mirrorsDir {
		return "", fmt.Errorf("invalid worktree agent %q", agent)
	}
	if !validName(label) {
		return "", fmt.Errorf("invalid worktree label %q", label)
	}
	return filepath.Join(m.Root, agent, label), nil
}

// Release keeps the worktree at wtPath and lets another run use it.
func (m *Manager) Release(wtPath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.active, wtPath)
}

func (m *Manager) lockMirror(ctx context.Context, mirrorDir string) (unlock func(), err error) {
	m.mu.Lock()
	if m.mirrorLocks == nil {
		m.mirrorLocks = map[string]chan struct{}{}
	}
	held, ok := m.mirrorLocks[mirrorDir]
	if !ok {
		held = make(chan struct{}, 1)
		m.mirrorLocks[mirrorDir] = held
	}
	m.mu.Unlock()
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) prepare(ctx context.Context, repo, label, existingBranch, token, wtPath string) (string, func() error, error) {
	authEnv := m.authEnv(token)
	mirrorDir := filepath.Join(m.Root, mirrorsDir, repo+".git")
	// This covers the clone from the mirror too, since a fetch by another run can prune refs that it reads.
	unlock, err := m.lockMirror(ctx, mirrorDir)
	if err != nil {
		return "", nil, fmt.Errorf("wait for mirror %s: %w", repo, err)
	}
	defer unlock()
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

	// The path is claimed, so anything there is a leftover.
	if err := os.RemoveAll(wtPath); err != nil {
		return "", nil, fmt.Errorf("remove leftover worktree %s: %w", wtPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o750); err != nil {
		return "", nil, fmt.Errorf("create worktree parent dir: %w", err)
	}
	// The guest can't follow a host worktree's pointers outside /work, so it gets a self-contained .git directory.
	if err := m.git(ctx, "", nil, "clone", "--no-hardlinks", mirrorDir, wtPath); err != nil {
		return "", nil, fmt.Errorf("clone worktree %s: %w", wtPath, err)
	}
	if err := m.git(ctx, wtPath, nil, "remote", "set-url", "origin", m.repoURL(repo)); err != nil {
		_ = os.RemoveAll(wtPath)
		return "", nil, fmt.Errorf("set origin url %s: %w", wtPath, err)
	}
	if existingBranch != "" {
		remoteRef := "refs/remotes/origin/" + existingBranch
		if err := m.git(ctx, wtPath, nil, "rev-parse", "--verify", "--quiet", remoteRef+"^{commit}"); err != nil {
			_ = os.RemoveAll(wtPath)
			return "", nil, fmt.Errorf("remote branch %q not found in %s", existingBranch, repo)
		}
		if err := m.git(ctx, wtPath, nil, "checkout", "-B", existingBranch, remoteRef); err != nil {
			_ = os.RemoveAll(wtPath)
			return "", nil, fmt.Errorf("checkout branch %s: %w", existingBranch, err)
		}
	} else {
		branch := "agent/" + label
		if err := m.git(ctx, wtPath, nil, "checkout", "-B", branch); err != nil {
			_ = os.RemoveAll(wtPath)
			return "", nil, fmt.Errorf("checkout branch %s: %w", branch, err)
		}
	}

	cleanup := func() error {
		defer m.Release(wtPath)
		return os.RemoveAll(wtPath)
	}
	return wtPath, cleanup, nil
}

// validName reports whether s can be one folder name of a worktree path.
func validName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\ ")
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

func (m *Manager) validateBranch(ctx context.Context, branch string) error {
	if branch == "" || branch == "@" || strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	bin := m.GitBin
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(ctx, bin, "check-ref-format", "--branch", branch)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("invalid branch name %q: %w: %s", branch, err, strings.TrimSpace(stderr.String()))
	}
	if strings.TrimRight(stdout.String(), "\r\n") != branch {
		return fmt.Errorf("invalid branch name %q", branch)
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

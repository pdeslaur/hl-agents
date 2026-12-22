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

// mirrorsDir is the folder under Root that holds the bare mirrors.
const mirrorsDir = "_repos"

// Manager maintains bare mirror clones under Root/_repos and creates ephemeral
// per-run worktrees under Root/<agent>/<label>, so agents working on the same
// label never share one.
type Manager struct {
	Root    string
	GitBin  string
	BaseURL string // defaults to "https://github.com"

	mu sync.Mutex
	// active holds the worktree paths of this process's runs. A worktree on
	// disk that isn't in it was left by a run that never cleaned up, such as
	// one interrupted by a restart.
	active map[string]bool
}

// Prepare ensures the bare mirror for repo ("owner/name") is up to date and
// checks out a fresh branch "agent/<label>" in Root/<agent>/<label>.
// A worktree left at that path by an earlier run is removed first; one still
// held by a run of this process is an error.
// When token is non-empty, it is sent as HTTP Basic auth for remote clone/fetch
// operations via environment config so it is never persisted in .git/config.
// It returns the worktree path and a cleanup function.
func (m *Manager) Prepare(ctx context.Context, repo, agent, label, token string) (string, func() error, error) {
	return m.prepareForBranch(ctx, repo, agent, label, "", token)
}

// PrepareBranch is like Prepare, except instead of cutting a fresh
// "agent/<label>" branch from the default branch, it checks out the existing
// remote branch at origin/<branch>. It returns an error if branch is invalid
// or does not exist on the remote.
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

// claim marks wtPath as held by a run of this process.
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

// Reuse claims the worktree that an earlier run of agent on label left, as it
// is. It never runs git in it, since the agent can have changed its config.
// Call Release once the run is over.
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

// path is where the worktree of agent on label goes.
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

func (m *Manager) prepare(ctx context.Context, repo, label, existingBranch, token, wtPath string) (string, func() error, error) {
	authEnv := m.authEnv(token)
	mirrorDir := filepath.Join(m.Root, mirrorsDir, repo+".git")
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
	// Clone locally into a self-contained .git directory so the guest microVM
	// does not depend on host-side worktree pointer paths outside /work.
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

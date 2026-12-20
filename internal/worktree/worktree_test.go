package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// newTestManager returns a Manager whose remote is a local bare repository
// with one commit adding README.md.
func newTestManager(t *testing.T) *Manager {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	tmp := t.TempDir()
	remoteRoot := filepath.Join(tmp, "remotes")
	origin := filepath.Join(remoteRoot, "pdeslaur", "demo.git")
	if err := os.MkdirAll(filepath.Dir(origin), 0o750); err != nil {
		t.Fatal(err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	// Create a bare origin repo with one commit.
	runGit(tmp, "init", "--bare", origin)
	seed := filepath.Join(tmp, "seed")
	runGit(tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "README.md")
	runGit(seed, "commit", "-m", "init")
	runGit(seed, "push", "origin", "HEAD")

	return &Manager{
		Root:    filepath.Join(tmp, "worktrees"),
		BaseURL: "file://" + remoteRoot,
	}
}

func TestManagerPrepareAndCleanup(t *testing.T) {
	mgr := newTestManager(t)

	wtPath, cleanup, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := filepath.Join(mgr.Root, "claude", "run-1"); wtPath != want {
		t.Fatalf("worktree path = %s, want %s", wtPath, want)
	}
	data, err := os.ReadFile(filepath.Join(wtPath, "README.md"))
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("worktree README.md = %q, err = %v", data, err)
	}
	fi, err := os.Stat(filepath.Join(wtPath, ".git"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("expected self-contained .git directory, stat=%v err=%v", fi, err)
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be removed, stat err = %v", wtPath, err)
	}
}

func TestManagerPrepareSameLabelDifferentAgents(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	triage, cleanupTriage, err := mgr.Prepare(ctx, "pdeslaur/demo", "issue-triage", "issue-53", "")
	if err != nil {
		t.Fatalf("Prepare issue-triage: %v", err)
	}
	defer cleanupTriage()
	polish, cleanupPolish, err := mgr.Prepare(ctx, "pdeslaur/demo", "issue-polish", "issue-53", "")
	if err != nil {
		t.Fatalf("Prepare issue-polish: %v", err)
	}
	defer cleanupPolish()

	if triage == polish {
		t.Fatalf("both agents got worktree %s", triage)
	}
}

func TestManagerPrepareRemovesLeftover(t *testing.T) {
	mgr := newTestManager(t)

	// A worktree left by a run that never cleaned up, such as one
	// interrupted by a restart.
	leftover := filepath.Join(mgr.Root, "claude", "run-1")
	if err := os.MkdirAll(leftover, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "stale.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wtPath, cleanup, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer cleanup()
	if _, err := os.Stat(filepath.Join(wtPath, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected leftover file to be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(wtPath, "README.md")); err != nil {
		t.Fatalf("expected fresh clone: %v", err)
	}
}

func TestManagerPrepareInUse(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	wtPath, cleanup, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, _, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", ""); err == nil {
		t.Fatal("second Prepare on a worktree in use succeeded")
	}
	if _, err := os.Stat(filepath.Join(wtPath, "README.md")); err != nil {
		t.Fatalf("worktree in use was disturbed: %v", err)
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	_, cleanup, err = mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare after cleanup: %v", err)
	}
	defer cleanup()
}

func TestManagerPrepareRejectsInvalidNames(t *testing.T) {
	mgr := &Manager{Root: t.TempDir()}
	for _, tc := range []struct{ agent, label string }{
		{"", "run-1"},
		{"_repos", "run-1"},
		{"..", "run-1"},
		{"a/b", "run-1"},
		{"claude", ""},
		{"claude", ".."},
		{"claude", "a b"},
	} {
		if _, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", tc.agent, tc.label, ""); err == nil {
			t.Errorf("Prepare(agent %q, label %q) succeeded, want error", tc.agent, tc.label)
		}
	}
}

package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestManagerPrepareAndCleanup(t *testing.T) {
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

	mgr := &Manager{
		Root:    filepath.Join(tmp, "worktrees"),
		BaseURL: "file://" + remoteRoot,
	}

	wtPath, cleanup, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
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

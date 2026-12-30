package worktree

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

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

	gitOutput(t, tmp, "init", "--bare", origin)
	seed := filepath.Join(tmp, "seed")
	gitOutput(t, tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, seed, "add", "README.md")
	gitOutput(t, seed, "commit", "-m", "init")
	gitOutput(t, seed, "push", "origin", "HEAD")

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
	if got, want := gitOutput(t, wtPath, "remote", "get-url", "origin"), mgr.BaseURL+"/pdeslaur/demo.git"; got != want {
		t.Errorf("origin = %q, want %q", got, want)
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be removed, stat err = %v", wtPath, err)
	}
}

// isolateGit keeps the developer's git settings, password prompts and proxy out of the test.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_ASKPASS", "")
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "")
	}
}

func TestManagerPrepareWithToken(t *testing.T) {
	isolateGit(t)

	const token = "test-token"
	creds := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	mgr := newTestManager(t)
	ctx := context.Background()
	remoteRoot := strings.TrimPrefix(mgr.BaseURL, "file://")
	origin := filepath.Join(remoteRoot, "pdeslaur", "demo.git")
	// A plain file server can serve a repository only after this command, and again after each push.
	gitOutput(t, origin, "update-server-info")

	files := http.FileServer(http.Dir(remoteRoot))
	srv := newLoopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "basic "+creds {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	}))
	mgr.BaseURL = srv.URL + "/"

	for _, bad := range []string{"", "wrong-token"} {
		if _, _, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", bad); err == nil {
			t.Fatalf("Prepare with token %q succeeded, want error", bad)
		}
	}

	_, cleanup, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", token)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	seed := filepath.Join(t.TempDir(), "seed")
	gitOutput(t, ".", "clone", origin, seed)
	gitOutput(t, seed, "commit", "--allow-empty", "-m", "update")
	gitOutput(t, seed, "push", "origin", "HEAD")
	gitOutput(t, origin, "update-server-info")

	wtPath, cleanup, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", token)
	if err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	defer cleanup()
	if got, want := gitOutput(t, wtPath, "rev-parse", "HEAD"), gitOutput(t, seed, "rev-parse", "HEAD"); got != want {
		t.Errorf("second HEAD = %s, want %s", got, want)
	}
	if got, want := gitOutput(t, wtPath, "remote", "get-url", "origin"), srv.URL+"/pdeslaur/demo.git"; got != want {
		t.Errorf("origin = %q, want %q", got, want)
	}

	// Root holds both the mirror and the worktree.
	err = filepath.WalkDir(mgr.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(creds)) {
			t.Errorf("%s contains the token, want it kept off the disk", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// newLoopbackServer listens again on the port it was given, because agent microVMs refuse connections to a
// listener opened on port 0.
func newLoopbackServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	addr := srv.Listener.Addr().String()
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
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

func TestManagerPrepareTogether(t *testing.T) {
	mgr := newTestManager(t)
	seed := filepath.Join(t.TempDir(), "seed")
	gitOutput(t, ".", "clone", mgr.BaseURL+"/pdeslaur/demo.git", seed)

	// The first round creates the mirror. The second updates it.
	for round := range 2 {
		gitOutput(t, seed, "commit", "--allow-empty", "-m", "update")
		gitOutput(t, seed, "push", "origin", "HEAD")
		want := gitOutput(t, seed, "rev-parse", "HEAD")

		var wg sync.WaitGroup
		var paths [4]string
		var errs [4]error
		for i := range paths {
			wg.Go(func() {
				paths[i], _, errs[i] = mgr.Prepare(t.Context(), "pdeslaur/demo", "claude", fmt.Sprintf("run-%d-%d", round, i), "")
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Errorf("round %d: Prepare %d: %v", round, i, err)
				continue
			}
			if got := gitOutput(t, paths[i], "rev-parse", "HEAD"); got != want {
				t.Errorf("round %d: HEAD of clone %d = %s, want %s", round, i, got, want)
			}
		}
	}
}

func TestManagerPrepareDuringSlowClone(t *testing.T) {
	isolateGit(t)
	mgr := newTestManager(t)
	remoteRoot := strings.TrimPrefix(mgr.BaseURL, "file://")
	gitOutput(t, filepath.Join(remoteRoot, "pdeslaur", "demo.git"), "update-server-info")

	files := http.FileServer(http.Dir(remoteRoot))
	started := make(chan struct{}, 1)
	finish := make(chan struct{})
	srv := newLoopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/pdeslaur/slow.git/") {
			select {
			case started <- struct{}{}:
			default:
			}
			<-finish
		}
		files.ServeHTTP(w, r)
	}))
	mgr.BaseURL = srv.URL

	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(finish)
	wg.Go(func() {
		// It fails in the end, because the remote has no such repository.
		_, _, _ = mgr.Prepare(context.Background(), "pdeslaur/slow", "claude", "run-1", "")
	})
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the slow clone didn't contact the remote within 30s")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-2", ""); err != nil {
		t.Errorf("Prepare on another repository: %v, want it not to wait", err)
	}

	cancel()
	if _, _, err := mgr.Prepare(ctx, "pdeslaur/slow", "claude", "run-3", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("Prepare on the same repository after cancel = %v, want %v", err, context.Canceled)
	}
}

func TestManagerPrepareRemovesLeftover(t *testing.T) {
	mgr := newTestManager(t)

	// Left by a run that never cleaned up, such as one interrupted by a restart.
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

// newEmptyManager returns a manager with an empty Root and no repository to clone, so a test that gets past
// validation fails without contacting github.com.
func newEmptyManager(t *testing.T) *Manager {
	t.Helper()
	return &Manager{Root: t.TempDir(), BaseURL: "file://" + t.TempDir()}
}

func checkRefused(t *testing.T, mgr *Manager, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want %q", err, want)
	}
	entries, err := os.ReadDir(mgr.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("Root holds %v, want it empty", entries)
	}
}

func TestManagerPrepareRejectsInvalidNames(t *testing.T) {
	for _, tc := range []struct{ agent, label, want string }{
		{"", "run-1", "invalid worktree agent"},
		{"_repos", "run-1", "invalid worktree agent"},
		{".", "run-1", "invalid worktree agent"},
		{"..", "run-1", "invalid worktree agent"},
		{"a/b", "run-1", "invalid worktree agent"},
		{`a\b`, "run-1", "invalid worktree agent"},
		{"claude", "", "invalid worktree label"},
		{"claude", ".", "invalid worktree label"},
		{"claude", "..", "invalid worktree label"},
		{"claude", "a b", "invalid worktree label"},
		{"claude", `a\b`, "invalid worktree label"},
	} {
		t.Run(fmt.Sprintf("agent %q, label %q", tc.agent, tc.label), func(t *testing.T) {
			mgr := newEmptyManager(t)
			_, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", tc.agent, tc.label, "")
			checkRefused(t, mgr, err, tc.want)
		})
	}
}

func TestManagerPrepareRejectsInvalidRepo(t *testing.T) {
	for _, repo := range []string{
		"",
		"noslash",
		"/demo",
		"pdeslaur/",
		"a/b/c",
		"../demo",
		"pdeslaur/..",
	} {
		t.Run(fmt.Sprintf("%q", repo), func(t *testing.T) {
			mgr := newEmptyManager(t)
			_, _, err := mgr.Prepare(context.Background(), repo, "claude", "run-1", "")
			checkRefused(t, mgr, err, "invalid repo")
		})
	}
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Errorf("%s = %q, err = %v, want %q", path, data, err, want)
	}
}

func checkInUse(t *testing.T, mgr *Manager, agent, label string) {
	t.Helper()
	if _, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", agent, label, ""); err == nil {
		t.Error("Prepare on a worktree in use succeeded, want error")
	}
	if _, err := mgr.Reuse(agent, label); err == nil {
		t.Error("Reuse on a worktree in use succeeded, want error")
	}
	if err := mgr.Remove(agent, label); err == nil {
		t.Error("Remove on a worktree in use succeeded, want error")
	}
}

func TestManagerReuseAndRelease(t *testing.T) {
	mgr := newTestManager(t)

	wtPath, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The agent can leave a config that git can't read.
	files := map[string]string{
		filepath.Join(wtPath, "README.md"):      "changed\n",
		filepath.Join(wtPath, ".git", "config"): "[broken\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkFiles := func() {
		t.Helper()
		for path, content := range files {
			checkFile(t, path, content)
		}
	}

	mgr.Release(wtPath)
	checkFiles()

	got, err := mgr.Reuse("claude", "run-1")
	if err != nil {
		t.Fatalf("Reuse: %v", err)
	}
	if got != wtPath {
		t.Errorf("Reuse = %s, want %s", got, wtPath)
	}
	checkFiles()
	checkInUse(t, mgr, "claude", "run-1")
	checkFiles()

	mgr.Release(wtPath)
	checkFiles()
	if _, err := mgr.Reuse("claude", "run-1"); err != nil {
		t.Errorf("Reuse after Release: %v", err)
	}
}

func TestManagerReuseErrorsReleaseClaim(t *testing.T) {
	mgr := newTestManager(t)
	target := t.TempDir()
	kept := filepath.Join(target, "kept.txt")
	if err := os.WriteFile(kept, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		label string
		plant func(wtPath string) error
	}{
		{"missing", func(string) error { return nil }},
		{"file", func(wtPath string) error { return os.WriteFile(wtPath, nil, 0o644) }},
		{"symlink", func(wtPath string) error { return os.Symlink(target, wtPath) }},
	} {
		t.Run(tc.label, func(t *testing.T) {
			wtPath := filepath.Join(mgr.Root, "claude", tc.label)
			if err := os.MkdirAll(filepath.Dir(wtPath), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := tc.plant(wtPath); err != nil {
				t.Fatal(err)
			}

			if got, err := mgr.Reuse("claude", tc.label); err == nil {
				t.Errorf("Reuse = %s, want error", got)
			}
			if _, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "claude", tc.label, ""); err != nil {
				t.Errorf("Prepare after failed Reuse: %v", err)
			}
			checkFile(t, kept, "kept\n")
		})
	}
}

func TestManagerRemove(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	wtPath, _, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	readme := filepath.Join(wtPath, "README.md")
	checkInUse(t, mgr, "claude", "run-1")
	checkFile(t, readme, "hello\n")

	mgr.Release(wtPath)
	if err := mgr.Remove("claude", "run-1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Errorf("expected worktree %s to be removed, stat err = %v", wtPath, err)
	}
	if err := mgr.Remove("claude", "run-1"); err != nil {
		t.Errorf("second Remove: %v", err)
	}
	if _, _, err := mgr.Prepare(ctx, "pdeslaur/demo", "claude", "run-1", ""); err != nil {
		t.Errorf("Prepare after Remove: %v", err)
	}
}

func TestManagerReuseAndRemoveRejectInvalidNames(t *testing.T) {
	mgr := newTestManager(t)
	if _, _, err := mgr.Prepare(context.Background(), "pdeslaur/demo", "claude", "run-1", ""); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	for _, tc := range []struct{ agent, label string }{
		{"_repos", "pdeslaur"}, // holds the mirror of pdeslaur/demo
		{"", "run-1"},
		{"..", "run-1"},
		{"a/b", "run-1"},
		{"claude", ""},
		{"claude", ".."},
		{"claude", "a b"},
	} {
		if _, err := mgr.Reuse(tc.agent, tc.label); err == nil {
			t.Errorf("Reuse(agent %q, label %q) succeeded, want error", tc.agent, tc.label)
		}
		if err := mgr.Remove(tc.agent, tc.label); err == nil {
			t.Errorf("Remove(agent %q, label %q) succeeded, want error", tc.agent, tc.label)
		}
	}
	if _, err := os.Stat(filepath.Join(mgr.Root, "_repos", "pdeslaur", "demo.git", "HEAD")); err != nil {
		t.Errorf("mirror was disturbed: %v", err)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestManagerPrepareBranch(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	remoteOrigin := strings.TrimPrefix(mgr.BaseURL, "file://") + "/pdeslaur/demo.git"
	seed := filepath.Join(t.TempDir(), "seed")
	gitOutput(t, ".", "clone", remoteOrigin, seed)
	defaultSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	gitOutput(t, seed, "checkout", "-b", "feat/pr-42")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("pr change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "pr.txt"), []byte("from pr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, seed, "add", "README.md", "pr.txt")
	gitOutput(t, seed, "commit", "-m", "pr commit")
	gitOutput(t, seed, "push", "origin", "feat/pr-42")
	prSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	wtPath, cleanup, err := mgr.PrepareBranch(ctx, "pdeslaur/demo", "pr-fixer", "pr-42", "feat/pr-42", "")
	if err != nil {
		t.Fatalf("PrepareBranch: %v", err)
	}
	defer cleanup()

	if got := gitOutput(t, wtPath, "rev-parse", "--abbrev-ref", "HEAD"); got != "feat/pr-42" {
		t.Errorf("branch = %q, want feat/pr-42", got)
	}
	if got := gitOutput(t, wtPath, "rev-parse", "HEAD"); got != prSHA {
		t.Errorf("HEAD = %s, want %s", got, prSHA)
	}
	if got := gitOutput(t, wtPath, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); got != "origin/feat/pr-42" {
		t.Errorf("upstream = %q, want origin/feat/pr-42", got)
	}
	data, err := os.ReadFile(filepath.Join(wtPath, "README.md"))
	if err != nil || string(data) != "pr change\n" {
		t.Errorf("README.md = %q, err = %v, want pr change", data, err)
	}

	issueWT, cleanupIssue, err := mgr.Prepare(ctx, "pdeslaur/demo", "issue-worker", "issue-1", "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer cleanupIssue()
	if got := gitOutput(t, issueWT, "rev-parse", "--abbrev-ref", "HEAD"); got != "agent/issue-1" {
		t.Errorf("default branch = %q, want agent/issue-1", got)
	}
	if got := gitOutput(t, issueWT, "rev-parse", "HEAD"); got != defaultSHA {
		t.Errorf("default HEAD = %s, want %s", got, defaultSHA)
	}

	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("pr change 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, seed, "commit", "-am", "pr commit 2")
	gitOutput(t, seed, "push", "origin", "feat/pr-42")
	prSHA2 := gitOutput(t, seed, "rev-parse", "HEAD")

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	wtPath2, cleanup2, err := mgr.PrepareBranch(ctx, "pdeslaur/demo", "pr-fixer", "pr-42", "feat/pr-42", "")
	if err != nil {
		t.Fatalf("second PrepareBranch: %v", err)
	}
	defer cleanup2()
	if got := gitOutput(t, wtPath2, "rev-parse", "HEAD"); got != prSHA2 {
		t.Errorf("second HEAD = %s, want %s", got, prSHA2)
	}
}

func TestManagerPrepareBranchMissing(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	_, _, err := mgr.PrepareBranch(ctx, "pdeslaur/demo", "pr-fixer", "pr-99", "does-not-exist", "")
	if err == nil {
		t.Fatal("PrepareBranch on missing remote branch succeeded, want error")
	}
	if !strings.Contains(err.Error(), "does-not-exist") {
		t.Errorf("error = %q, want branch name mentioned", err)
	}

	wtPath := filepath.Join(mgr.Root, "pr-fixer", "pr-99")
	if _, statErr := os.Stat(wtPath); !os.IsNotExist(statErr) {
		t.Errorf("expected failed worktree %s to be cleaned up, stat err = %v", wtPath, statErr)
	}

	// The worktree claim must have been released on error.
	_, cleanup, err := mgr.Prepare(ctx, "pdeslaur/demo", "pr-fixer", "pr-99", "")
	if err != nil {
		t.Fatalf("Prepare after failed PrepareBranch: %v", err)
	}
	defer cleanup()
}

func TestManagerPrepareBranchRejectsInvalidBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for _, branch := range []string{
		"",
		"-",
		"-evil",
		"--orphan",
		"@",
		"@{-1}",
		"HEAD",
		"a..b",
		"foo bar",
		"foo:bar",
		"a/b/",
		".hidden",
		"a.lock",
	} {
		t.Run(fmt.Sprintf("%q", branch), func(t *testing.T) {
			mgr := newEmptyManager(t)
			_, _, err := mgr.PrepareBranch(context.Background(), "pdeslaur/demo", "pr-fixer", "pr-1", branch, "")
			checkRefused(t, mgr, err, "invalid branch name")
		})
	}
}

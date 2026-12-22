package dispatcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// fakeHost stands in for the rex and podman commands. It outlives the servers
// that use it, as the real ones outlive hl-agentd.
type fakeHost struct {
	mu         sync.Mutex
	sessions   map[string]bool
	containers map[string]bool
	n          int
	// ended unblocks the rex wait of a block, with its exit code.
	ended map[string]chan int
	// failKill, failRm and failLs make rex kill, podman rm and rex ls fail.
	failKill, failRm, failLs bool
}

func newFakeHost() *fakeHost {
	return &fakeHost{sessions: map[string]bool{}, containers: map[string]bool{}, ended: map[string]chan int{}}
}

func (h *fakeHost) exec(ctx context.Context, _ string, args ...string) ([]byte, int, error) {
	fail := func(msg string) ([]byte, int, error) { return nil, 1, errors.New(msg) }
	h.mu.Lock()
	defer h.mu.Unlock()
	switch args[0] {
	case "new":
		h.n++
		id := fmt.Sprintf("session:%d", h.n)
		h.sessions[id] = true
		h.containers[args[slices.Index(args, "--name")+1]] = true
		h.ended["block:"+id] = make(chan int, 1)
		return fmt.Appendf(nil, `{"session_id":%q,"initial_windows":[{"block_ids":[%q]}]}`, id, "block:"+id), 0, nil
	case "wait":
		ended := h.ended[args[len(args)-1]]
		h.mu.Unlock()
		defer h.mu.Lock()
		select {
		case code := <-ended:
			if code != 0 {
				return nil, code, errors.New("exit status")
			}
			return nil, 0, nil
		case <-ctx.Done():
			return nil, 1, ctx.Err()
		}
	case "kill":
		if h.failKill || !h.sessions[args[1]] {
			return fail("can't kill " + args[1])
		}
		delete(h.sessions, args[1])
		return nil, 0, nil
	case "ls":
		if h.failLs {
			return fail("no rex server")
		}
		var ids []string
		for id := range h.sessions {
			ids = append(ids, fmt.Sprintf(`{"session_id":%q}`, id))
		}
		return []byte(`{"sessions":[` + strings.Join(ids, ",") + `]}`), 0, nil
	case "rm":
		if h.failRm {
			return fail("can't remove container")
		}
		delete(h.containers, args[len(args)-1])
		return nil, 0, nil
	case "ps":
		var names []string
		for name := range h.containers {
			names = append(names, name)
		}
		return []byte(strings.Join(names, "\n") + "\n"), 0, nil
	}
	return fail("unexpected command " + args[0])
}

func (h *fakeHost) set(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
}

func (h *fakeHost) state() (sessions, containers []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id := range h.sessions {
		sessions = append(sessions, id)
	}
	for name := range h.containers {
		containers = append(containers, name)
	}
	return sessions, containers
}

func (h *fakeHost) check(t *testing.T, sessions, containers int) {
	t.Helper()
	if s, c := h.state(); len(s) != sessions || len(c) != containers {
		t.Errorf("open sessions = %v, containers = %v, want %d and %d", s, c, sessions, containers)
	}
}

// restartFixture is one host that hl-agentd starts on again and again.
type restartFixture struct {
	t    *testing.T
	dir  string
	host *fakeHost
	log  bytes.Buffer
	// paths has the agent audit paths, with findings, instead of working on
	// issues, with questions.
	paths bool
}

func newRestartFixture(t *testing.T) *restartFixture {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "remote", "example", "app.git")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	return &restartFixture{t: t, dir: dir, host: newFakeHost()}
}

// ctx logs to f.log.
func (f *restartFixture) ctx() context.Context {
	return clog.WithLogger(f.t.Context(), clog.New(slog.NewTextHandler(&f.log, nil)))
}

func (f *restartFixture) stateDir() string { return filepath.Join(f.dir, "state") }

// start is a new hl-agentd, and stop has it stop like SIGTERM does.
func (f *restartFixture) start() (s *Server, ctx context.Context, stop func()) {
	f.t.Helper()
	questions, err := question.Open(QuestionsFile(f.stateDir()))
	if err != nil {
		f.t.Fatal(err)
	}
	work := filepath.Join(f.dir, "work")
	agent := fleet.Agent{
		Image: "agent", Command: []string{"claude"}, Repos: []string{"example/app"}, TTL: "1h", KeepOpen: true,
		STSIdentity: "agents",
		Skills:      map[string]map[string]string{"review": {"SKILL.md": "---\nname: review\ndescription: Reviews.\n---\n"}},
	}
	if f.paths {
		agent.IssuesIdentity = "issues"
		agent.Trigger = &fleet.Trigger{GitHubPaths: &fleet.GitHubPathsTrigger{}}
	} else {
		agent.QuestionIdentity = "questions"
		agent.Trigger = &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{}}
	}
	r := &runner.RexKrunRunner{Exec: f.host.exec, Poll: time.Hour, EnvDir: EnvDir(f.stateDir())}
	s = &Server{
		Config: fleet.Config{
			WorkDir:  work,
			StateDir: f.stateDir(),
			Agents:   map[string]fleet.Agent{"claude": agent},
		},
		Runner:          r,
		SessionOpen:     r.SessionOpen,
		CloseSession:    r.CloseSession,
		RemoveContainer: r.RemoveContainer,
		Containers:      r.Containers,
		Worktrees:       &worktree.Manager{Root: work, BaseURL: filepath.Join(f.dir, "remote")},
		GitHubAuth:      identMinter{},
		Questions:       questions,
		ToolBinary:      "/usr/bin/hl-agentd",
	}
	ctx, stop = context.WithCancel(f.ctx())
	f.t.Cleanup(func() {
		stop()
		waitEnded(f.t, s, "claude") // it still writes to f.dir
	})
	s.CleanUpInterrupted(ctx)
	s.StartScheduler(ctx)
	return s, ctx, stop
}

// run starts a scheduled run on issue and waits until its session is open.
func (f *restartFixture) run(ctx context.Context, s *Server, issue int) {
	f.t.Helper()
	label := reconcile.RunLabel(issue)
	req := DispatchRequest{Agent: "claude", Repo: "example/app", Label: label, issue: issue, prompt: "Fix it"}
	if f.paths {
		req.pathWork = &reconcile.PathWork{Path: "internal"}
	}
	if _, err := s.DispatchAsync(ctx, req); err != nil {
		f.t.Fatal(err)
	}
	for range 1000 {
		s.mu.Lock()
		rec := *s.runs[len(s.runs)-1]
		s.mu.Unlock()
		if rec.SessionID != "" {
			return
		}
		if rec.Status == "failed" {
			f.t.Fatalf("run failed: %s", rec.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatal("run didn't start")
}

// files lists what runs left: temporary folders, token files, saved runs and
// checkouts.
func (f *restartFixture) files() []string {
	f.t.Helper()
	var out []string
	for _, root := range append(tempRoots(f.stateDir()), EnvDir(f.stateDir()), filepath.Join(f.stateDir(), "runs"), filepath.Join(f.dir, "work", "claude")) {
		entries, err := os.ReadDir(root)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.t.Fatal(err)
		}
		for _, e := range entries {
			out = append(out, filepath.Join(filepath.Base(root), e.Name()))
		}
	}
	return out
}

// runFileCount is how many entries files lists for one scheduled run on an
// issue: three temporary folders, its token file, its saved run and its
// checkout.
const runFileCount = 6

func (f *restartFixture) checkFiles(want int) {
	f.t.Helper()
	if got := f.files(); len(got) != want {
		f.t.Errorf("files left = %v, want %d", got, want)
	}
}

func (f *restartFixture) savedRun() string {
	f.t.Helper()
	files, err := filepath.Glob(filepath.Join(f.stateDir(), "runs", "*.json"))
	if err != nil || len(files) != 1 {
		f.t.Fatalf("saved runs = %v, %v, want one", files, err)
	}
	return files[0]
}

func TestCleanUpInterrupted(t *testing.T) {
	for _, crash := range []bool{true, false} {
		t.Run(fmt.Sprintf("crash=%t", crash), func(t *testing.T) {
			f := newRestartFixture(t)
			// A session and a container that hl-agentd didn't start.
			f.host.sessions["session:mine"] = true
			f.host.containers["hl-agents-proxy"] = true
			f.host.containers["hl-agents_notes"] = true

			s, ctx, stop := f.start()
			f.run(ctx, s, 7)
			if !crash {
				stop()
				waitEnded(t, s, "claude")
			}
			f.host.check(t, 2, 3)
			raw, err := os.ReadFile(f.savedRun())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "tok-") {
				t.Errorf("saved run has a token: %s", raw)
			}
			want := runFileCount
			if !crash {
				want-- // the runner deleted the token file
			}
			f.checkFiles(want)

			f.start()
			f.host.check(t, 1, 2)
			f.checkFiles(0)
			for _, keep := range []string{"work/_repos/example/app.git", "state/transcripts/claude/issue-7_*"} {
				if m, _ := filepath.Glob(filepath.Join(f.dir, keep)); len(m) != 1 {
					t.Errorf("%s matches %v, want it kept", keep, m)
				}
			}
			if log := f.log.String(); !strings.Contains(log, `msg="run interrupted by a restart" agent=claude label=issue-7 repo=example/app issue=7`) {
				t.Errorf("interrupted run not logged: %s", log)
			}
		})
	}
}

func TestCleanUpFindings(t *testing.T) {
	f := newRestartFixture(t)
	f.paths = true
	s, ctx, _ := f.start()
	f.run(ctx, s, 7)
	if files := f.files(); !slices.ContainsFunc(files, func(p string) bool { return strings.HasPrefix(p, "findings/") }) {
		t.Fatalf("files = %v, want a findings folder", files)
	}
	f.start()
	f.host.check(t, 0, 0)
	f.checkFiles(0)
}

func TestCleanUpSessionGone(t *testing.T) {
	f := newRestartFixture(t)
	s, ctx, _ := f.start()
	f.run(ctx, s, 7)
	clear(f.host.sessions)
	f.start()
	f.host.check(t, 0, 0)
	f.checkFiles(0)
}

// A run that can't be cleaned up keeps its files, and no other run starts on
// its issue until it is.
func TestCleanUpFails(t *testing.T) {
	for _, tt := range []struct {
		name string
		fail func(*fakeHost) *bool
		// sessions is how many sessions each run has left.
		sessions int
	}{
		{"session can't be closed", func(h *fakeHost) *bool { return &h.failKill }, 1},
		{"microVM can't be removed", func(h *fakeHost) *bool { return &h.failRm }, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRestartFixture(t)
			s, ctx, _ := f.start()
			f.run(ctx, s, 7)
			f.run(ctx, s, 8)
			f.host.set(func() { *tt.fail(f.host) = true })

			s, ctx, _ = f.start()
			f.host.check(t, 2*tt.sessions, 2)
			f.checkFiles(2 * runFileCount)
			if _, err := s.Dispatch(ctx, DispatchRequest{Agent: "claude", Label: "issue-7"}); !errors.Is(err, errInvalidRequest) {
				t.Errorf("Dispatch on the held issue = %v, want errInvalidRequest", err)
			}
			if s.held("claude", "issue-70") {
				t.Error("another issue is held too")
			}

			f.host.set(func() { *tt.fail(f.host) = false })
			s.checkRuns(ctx)
			f.host.check(t, 0, 0)
			f.checkFiles(0)
			if s.held("claude", "issue-7") {
				t.Error("issue still held")
			}
		})
	}
}

func TestReconcileSkipsHeldIssue(t *testing.T) {
	f := newRestartFixture(t)
	s, ctx, _ := f.start()
	f.run(ctx, s, 7)
	f.host.set(func() { f.host.failKill = true })
	s, ctx, _ = f.start()
	var skipped bool
	s.SourceFor = func(*fleet.Trigger) (reconcile.Source, error) {
		return sourceFunc(func(skip reconcile.SkipFunc) {
			skipped = skip("example/app", "issue-7") && !skip("example/app", "issue-9")
		}), nil
	}
	a := s.Config.Agents["claude"]
	a.Prompt = "Fix it"
	s.Config.Agents["claude"] = a
	if _, err := s.Reconcile(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	if !skipped {
		t.Error("the sweep didn't skip only the held issue")
	}
}

// sourceFunc finds no work, and shows the sweep's skip function.
type sourceFunc func(reconcile.SkipFunc)

func (f sourceFunc) Next(_ context.Context, _ []string, _ reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	f(skip)
	return nil, nil
}

func TestTimedOutRun(t *testing.T) {
	// timedOut returns a server whose run reached its time limit.
	timedOut := func(t *testing.T) (*restartFixture, *Server, context.Context) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.ended["block:session:1"] <- 1
		waitEnded(t, s, "claude")
		s.checkRuns(ctx)
		f.host.check(t, 1, 1)
		f.checkFiles(1) // its saved run
		return f, s, ctx
	}
	t.Run("session closed later", func(t *testing.T) {
		f, s, ctx := timedOut(t)
		f.host.set(func() { clear(f.host.sessions) })
		s.checkRuns(ctx)
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
	t.Run("agent exits later", func(t *testing.T) {
		f, s, ctx := timedOut(t)
		f.host.set(func() { clear(f.host.containers) })
		s.checkRuns(ctx)
		f.host.check(t, 1, 0) // its output can still be read
		f.checkFiles(0)
	})
	t.Run("restart", func(t *testing.T) {
		f, _, _ := timedOut(t)
		f.start()
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
}

func TestFinishedRunIsForgotten(t *testing.T) {
	f := newRestartFixture(t)
	s, ctx, _ := f.start()
	f.run(ctx, s, 7)
	f.host.set(func() { clear(f.host.containers) }) // podman run --rm
	f.host.ended["block:session:1"] <- 0
	waitEnded(t, s, "claude")
	f.checkFiles(0)
	f.start()
	f.host.check(t, 1, 0) // keepOpen
}

func TestCleanUpKeepsOpenInteractive(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := newRestartFixture(t)
			s, ctx, _ := f.start()
			if _, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Label: "fix"}); err != nil {
				t.Fatal(err)
			}
			before := f.files()
			if legacy { // left by an hl-agentd that didn't save its runs
				if err := errors.Join(os.Remove(f.savedRun()), os.RemoveAll(EnvDir(f.stateDir()))); err != nil {
					t.Fatal(err)
				}
				before = f.files()
			}

			s, ctx, _ = f.start()
			f.host.check(t, 1, 1)
			if got := f.files(); !slices.Equal(got, before) {
				t.Errorf("files = %v, want %v", got, before)
			}
			if strings.Contains(f.log.String(), "interrupted by a restart") {
				t.Errorf("open interactive run logged as interrupted: %s", f.log.String())
			}

			// Once the person closes it, only its clone stays.
			f.host.set(func() { clear(f.host.sessions) })
			if legacy {
				f.start()
			} else {
				s.checkRuns(ctx)
			}
			f.host.check(t, 0, 0)
			if got := f.files(); !slices.Equal(got, []string{"claude/fix"}) {
				t.Errorf("files = %v, want only the clone", got)
			}
		})
	}
}

func TestCleanUpUnreadable(t *testing.T) {
	for _, content := range []string{"{", "{}"} {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		bad := f.savedRun()
		f.run(ctx, s, 8)
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		s, ctx, _ = f.start()
		s.checkRuns(ctx)
		f.host.check(t, 2, 2)
		f.checkFiles(2 * runFileCount)
		if log := f.log.String(); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, bad) {
			t.Errorf("no error about %s: %s", bad, log)
		}
		if !s.held("claude", "issue-7") || !s.held("claude", "issue-8") {
			t.Error("an issue whose agent may still be working isn't held")
		}
	}
}

func TestCleanUpStrays(t *testing.T) {
	f := newRestartFixture(t)
	stray := transcript.ContainerName("claude", transcript.NewRun("", "claude", "issue-3", time.Now()))
	f.host.containers[stray] = true
	roots := tempRoots(f.stateDir())
	for _, root := range roots {
		if err := os.MkdirAll(filepath.Join(root, "issue-3-1"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	f.host.failRm = true
	f.start()
	f.host.check(t, 0, 1)
	f.checkFiles(len(roots)) // its microVM may be using them

	f.host.failRm = false
	f.start()
	f.host.check(t, 0, 0)
	f.checkFiles(0)
}

func TestCleanUpUsageCheck(t *testing.T) {
	f := newRestartFixture(t)
	s, ctx, _ := f.start()
	a := s.Config.Agents["claude"]
	go func() { _, _ = s.checkGoogle(ctx, "claude", a, []string{"agy"}, false, true) }()
	for range 1000 {
		s.mu.Lock()
		n := len(s.savedRuns)
		s.mu.Unlock()
		if n == 1 {
			if raw, _ := os.ReadFile(f.savedRun()); strings.Contains(string(raw), "session:1") {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.host.check(t, 1, 1)
	f.checkFiles(2)
	f.start()
	f.host.check(t, 0, 0)
	f.checkFiles(0)
}

// A Rex server that isn't up yet, such as after a reboot, isn't a closed
// session.
func TestCleanUpRexUnavailable(t *testing.T) {
	f := newRestartFixture(t)
	s, ctx, _ := f.start()
	f.run(ctx, s, 7)
	f.host.set(func() { clear(f.host.sessions); f.host.failLs = true })
	s, ctx, _ = f.start()
	f.host.check(t, 0, 1)
	f.checkFiles(runFileCount)
	f.host.set(func() { f.host.failLs = false })
	s.checkRuns(ctx)
	f.host.check(t, 0, 0)
	f.checkFiles(0)
}

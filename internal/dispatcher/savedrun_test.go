package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// fakeHost stands in for the rex and podman commands. It outlives the servers that use it, as the real ones do.
type fakeHost struct {
	mu         sync.Mutex
	sessions   map[string]bool
	containers map[string]bool
	// windows has the open tabs, by window ID.
	windows map[string]fakeWindow
	n       int
	// ended unblocks every rex wait of a block, with its exit code. A block that isn't in it is closed.
	ended      map[string]chan int
	rexStarted time.Time
	// waitedFor is the time limit of the last rex wait.
	waitedFor time.Duration
	// failKill, failRm and failLs make rex kill, podman rm and rex ls fail.
	failKill, failRm, failLs bool
}

func newFakeHost() *fakeHost {
	return &fakeHost{sessions: map[string]bool{}, containers: map[string]bool{}, windows: map[string]fakeWindow{}, ended: map[string]chan int{}}
}

type fakeWindow struct{ session, block string }

func (h *fakeHost) open(session, block string, args []string) (window string) {
	window = fmt.Sprintf("window:%d", h.n)
	h.windows[window] = fakeWindow{session, block}
	h.containers[args[slices.Index(args, "--name")+1]] = true
	h.ended[block] = make(chan int, 1)
	return window
}

func (h *fakeHost) close(window string) {
	block := h.windows[window].block
	delete(h.windows, window)
	select {
	case h.ended[block] <- 1:
	default: // its process already ended
	}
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
		window := h.open(id, "block:"+id, args)
		return fmt.Appendf(nil, `{"session_id":%q,"initial_windows":[{"window_id":%q,"block_ids":[%q]}]}`, id, window, "block:"+id), 0, nil
	case "window":
		id := args[slices.Index(args, "-s")+1]
		if !h.sessions[id] {
			return nil, 3, errors.New("not found")
		}
		switch args[1] {
		case "new":
			h.n++
			block := fmt.Sprintf("block:%d", h.n)
			return fmt.Appendf(nil, `{"window_id":%q,"block_ids":[%q]}`, h.open(id, block, args), block), 0, nil
		case "close":
			h.close(args[len(args)-1])
			return nil, 0, nil
		}
		var ids []string
		for window, w := range h.windows {
			if w.session == id {
				ids = append(ids, fmt.Sprintf(`{"window_id":%q}`, window))
			}
		}
		return []byte(`{"windows":[` + strings.Join(ids, ",") + `]}`), 0, nil
	case "wait":
		ended, ok := h.ended[args[len(args)-1]]
		if !ok {
			return nil, 3, errors.New("not found")
		}
		limit, err := time.ParseDuration(args[slices.Index(args, "--for")+1])
		if err != nil || limit <= 0 {
			return nil, 2, errors.New("--for must be greater than zero")
		}
		h.waitedFor = limit
		h.mu.Unlock()
		defer h.mu.Lock()
		select {
		case code := <-ended:
			ended <- code
			out := fmt.Appendf(nil, `{"exit_code":%d}`, code)
			if code != 0 {
				return out, code, errors.New("exit status")
			}
			return out, 0, nil
		case <-time.After(limit):
			return nil, 1, errors.New("wait timed out")
		case <-ctx.Done():
			return nil, 1, ctx.Err()
		}
	case "kill":
		if h.failKill || !h.sessions[args[1]] {
			return fail("can't kill " + args[1])
		}
		delete(h.sessions, args[1])
		for window, w := range h.windows {
			if w.session == args[1] {
				h.close(window)
			}
		}
		return nil, 0, nil
	case "server":
		return fmt.Appendf(nil, `{"started_at":%q}`, h.rexStarted.Format(time.RFC3339Nano)), 0, nil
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

// restartRex ends every process, and leaves the sessions open without them.
func (h *fakeHost) restartRex() {
	time.Sleep(time.Second) // a session opened at this very moment would count as newer
	h.set(func() { h.rexStarted = time.Now() })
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
	log  logBuffer
	// paths has the agent audit paths, with findings, instead of working on issues, with questions.
	paths bool
	// hooks, when set, are the hooks of every run.
	hooks    *fakeHooks
	change   func(*fleet.Agent)
	noAgents bool
	// outdated has the agent's config be in Outdated.
	outdated bool
	// group, when set, is the session that runs share.
	group *runner.Group
	// poll is how often hl-agentd checks its runs, an hour when zero.
	poll time.Duration
	gh   *githubtest.GitHub
	// crash ends the last hl-agentd without letting it clean up.
	crash func()
}

// logBuffer is a bytes.Buffer that runs can log to while a test reads it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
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
	return &restartFixture{t: t, dir: dir, host: newFakeHost(), gh: newQuestionGitHub(t), crash: func() {}}
}

func (f *restartFixture) ctx() context.Context {
	return clog.WithLogger(f.t.Context(), clog.New(slog.NewTextHandler(&f.log, nil)))
}

func (f *restartFixture) stateDir() string { return filepath.Join(f.dir, "state") }

// start is a new hl-agentd, and stop has it stop like SIGTERM does. The one before crashes, unless it was stopped.
func (f *restartFixture) start() (s *Server, ctx context.Context, stop func()) {
	f.t.Helper()
	f.crash()
	crashed := make(chan struct{})
	f.crash = sync.OnceFunc(func() { close(crashed) })
	exec := func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
		out, code, err := f.host.exec(ctx, name, args...)
		select {
		case <-crashed:
			<-ctx.Done()
			return nil, 1, ctx.Err()
		default:
			return out, code, err
		}
	}
	poll := f.poll
	if poll == 0 {
		poll = time.Hour
	}
	questions, err := githubissues.OpenQuestions(githubissues.QuestionsFile(f.stateDir()))
	if err != nil {
		f.t.Fatal(err)
	}
	work := filepath.Join(f.dir, "work")
	agent := testAgent()
	agent.CLIs[0].Command = []string{"claude"}
	agent.TTL = "1h"
	agent.KeepOpen = "10m"
	agent.STSIdentity = "agents"
	agent.Prompt = "Work"
	agent.Skills = map[string]map[string]string{"review": {"SKILL.md": "---\nname: review\ndescription: Reviews.\n---\n"}}
	if f.paths {
		agent.IssuesIdentity = "issues"
		agent.Reconciler = &fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal"}}}
	} else {
		agent.QuestionIdentity = "questions"
		agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
	}
	if f.change != nil {
		f.change(&agent)
	}
	r := &runner.RexKrunRunner{Exec: exec, Poll: poll, EnvDir: EnvDir(f.stateDir()), GroupsFile: filepath.Join(f.stateDir(), "sessions.json")}
	s = newTestServer(f.t, f.stateDir(), "claude", agent)
	s.Config.WorkDir = work
	s.Runner = r
	s.SessionOpen = r.SessionOpen
	s.SessionAlive = r.SessionAlive
	s.WaitRun = r.Wait
	s.TabOpen = r.TabOpen
	s.CloseTab = r.CloseTab
	s.RemoveContainer = r.RemoveContainer
	s.Containers = r.Containers
	s.OpenGroups = r.OpenGroups
	s.CloseGroup = r.CloseGroup
	s.Worktrees = &worktree.Manager{Root: work, BaseURL: filepath.Join(f.dir, "remote")}
	s.GitHubAuth = identMinter{}
	s.Questions = questions
	s.ToolBinary = "/usr/bin/hl-agentd"
	useGitHub(s, f.gh)
	s.triggerPoll = poll
	if f.hooks != nil {
		s.restoreHooks = f.hooks.restore
	}
	if f.noAgents {
		s.Config.Agents = nil
	}
	if f.outdated {
		s.Config.Agents, s.Config.Outdated = nil, s.Config.Agents
	}
	ctx, stop = context.WithCancel(f.ctx())
	f.t.Cleanup(func() {
		stop()
		waitEnded(f.t, s, "claude") // it still writes to f.dir
	})
	s.RestoreRuns(ctx)
	s.StartScheduler(ctx)
	return s, ctx, stop
}

// run starts a scheduled run on issue and waits until its session is open.
func (f *restartFixture) run(ctx context.Context, s *Server, issue int) {
	f.t.Helper()
	label := reconcile.IssueRunLabel(issue)
	req := DispatchRequest{Agent: "claude", Repo: "example/app", Label: label, issue: issue, work: fmt.Sprintf("#%d", issue), group: f.group, prompt: "Fix it"}
	if f.paths {
		var err error
		req.hooks, err = s.hooksFrom("claude", s.Config.Agents["claude"], "example/app", issue, []byte(`{"pathWork":{"path":"internal","treeSha":"abc","commit":"commit-1"}}`))
		if err != nil {
			f.t.Fatal(err)
		}
	} else {
		req.hooks = s.sharedTriggers().questions.Hooks("claude", s.Config.Agents["claude"], "example/app", issue)
	}
	if f.hooks != nil {
		req.hooks = f.hooks
	}
	if _, err := s.DispatchAsync(ctx, req); err != nil {
		f.t.Fatal(err)
	}
	synctest.Wait()
	rec := s.runs.list()[0]
	if rec.SessionID == "" {
		f.t.Fatalf("run didn't start: status %s, error %q", rec.Status, rec.Error)
	}
}

// files lists what runs left: temporary folders, token files, saved runs and checkouts.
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

// runFileCount is what files lists for one scheduled run on an issue: three temporary folders, its token file, its
// saved run and its checkout.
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
			synctest.Test(t, func(t *testing.T) {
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
				f.checkFiles(runFileCount)

				f.host.restartRex()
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
		})
	}
}

func TestCleanUpFindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.paths = true
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		if files := f.files(); !slices.ContainsFunc(files, func(p string) bool { return strings.HasPrefix(p, "findings/") }) {
			t.Fatalf("files = %v, want a findings folder", files)
		}
		f.host.restartRex()
		f.start()
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
}

// shareSession has every run of f join the session of its repository.
func (f *restartFixture) shareSession() {
	f.group = &runner.Group{Key: "example/app", Name: "app", Tab: "claude #7"}
}

func (f *restartFixture) checkWindows(want ...string) {
	f.t.Helper()
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	if got := slices.Sorted(maps.Keys(f.host.windows)); !slices.Equal(got, want) {
		f.t.Errorf("open windows = %v, want %v", got, want)
	}
}

func TestRunJoinsSessionAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.shareSession()
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		before := f.record(s)
		if before.WindowID != "window:1" {
			t.Errorf("record = %+v, want its window", before)
		}

		s, ctx, _ = f.start()
		if got := f.record(s); got != before {
			t.Errorf("picked-up run = %+v, want %+v", got, before)
		}
		f.run(ctx, s, 8)
		f.host.check(t, 1, 2)
		f.checkWindows("window:1", "window:2")
	})
}

func TestRunKeepsIssueSessionAfterUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const issueKey = "example/app #7"
		f := newRestartFixture(t)
		f.group = &runner.Group{Key: issueKey, Name: "app #7 Fix login", Tab: "claude"}
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		before := f.record(s)

		f.shareSession()
		s, ctx, _ = f.start()
		if got := f.record(s); got != before {
			t.Errorf("picked-up run = %+v, want %+v", got, before)
		}
		f.run(ctx, s, 8)
		f.run(ctx, s, 9)
		f.host.check(t, 2, 3)
		checkGroupRun(t, groupRuns(t, s, issueKey), "running", "")
		runs := groupRuns(t, s, "example/app").Runs
		if len(runs) != 2 || runs[0].SessionID != runs[1].SessionID || runs[0].SessionID == before.SessionID {
			t.Errorf("runs of the repository = %+v, want two in one session other than %s", runs, before.SessionID)
		}
	})
}

func TestCleanUpInterruptedClosesOnlyItsTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.shareSession()
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.set(func() { f.host.windows["window:mine"] = fakeWindow{session: "session:1"} })
		f.host.restartRex()
		f.start()
		f.host.check(t, 1, 0)
		f.checkWindows("window:mine")
		f.checkFiles(0)
	})
}

func TestSharedSessionEndsWithItsLastRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.shareSession()
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.run(ctx, s, 8)
		f.host.set(func() { clear(f.host.containers) }) // podman run --rm
		f.host.ended["block:session:1"] <- 0
		time.Sleep(5 * time.Minute)
		f.checkWindows("window:1", "window:2")
		f.host.ended["block:2"] <- 0
		time.Sleep(6 * time.Minute)
		f.checkWindows("window:2")
		f.host.check(t, 1, 0)
		time.Sleep(5 * time.Minute)
		f.host.check(t, 0, 0)
	})
}

func TestCleanUpSessionGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		clear(f.host.sessions)
		f.start()
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
}

// A run that can't be cleaned up keeps its files, and no other run starts on its issue until it is.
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
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				s, ctx, _ := f.start()
				f.run(ctx, s, 7)
				f.run(ctx, s, 8)
				f.host.set(func() { *tt.fail(f.host) = true })
				f.host.restartRex()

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
		})
	}
}

func TestReconcileSkipsHeldIssue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.set(func() { f.host.failKill = true })
		f.host.restartRex()
		s, ctx, _ = f.start()
		var skipped bool
		s.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) {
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
	})
}

// sourceFunc finds no work, and shows the sweep's skip function.
type sourceFunc func(reconcile.SkipFunc)

func (f sourceFunc) Next(_ context.Context, _ []string, _ reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	f(skip)
	return nil, nil
}

func keepOpen(v string) func(*fleet.Agent) {
	return func(a *fleet.Agent) { a.KeepOpen = v }
}

func TestTimedOutRun(t *testing.T) {
	for _, keep := range []string{"10m", "0s"} {
		t.Run("keepOpen="+keep, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t) // ttl is 1h
				f.change = keepOpen(keep)
				f.host.sessions["session:mine"] = true
				s, ctx, _ := f.start()
				f.run(ctx, s, 7)
				time.Sleep(59 * time.Minute)
				f.host.check(t, 2, 1)
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				f.host.check(t, 1, 0)
				f.checkFiles(0)
				if got := f.record(s); got.Status != "failed" || got.ExitCode != 1 {
					t.Errorf("record = %+v, want failed with exit code 1", got)
				}
			})
		})
	}
}

func TestTimedOutRunCleanUpFails(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		fail                 func(*fakeHost) *bool
		sessions, containers int
	}{
		{"session can't be closed", func(h *fakeHost) *bool { return &h.failKill }, 1, 0},
		{"microVM can't be removed", func(h *fakeHost) *bool { return &h.failRm }, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				s, ctx, _ := f.start()
				f.run(ctx, s, 7)
				f.host.set(func() { *tt.fail(f.host) = true })
				time.Sleep(61 * time.Minute)
				synctest.Wait()
				s.checkRuns(ctx)
				f.host.check(t, tt.sessions, tt.containers)
				f.checkFiles(1) // its saved run
				if log := f.log.String(); !strings.Contains(log, "clean up after run failed") {
					t.Errorf("failed cleanup not logged: %s", log)
				}

				f.host.set(func() { *tt.fail(f.host) = false })
				s.checkRuns(ctx)
				f.host.check(t, 0, 0)
				f.checkFiles(0)
			})
		})
	}
}

// The microVM of an agent that exited is retried without closing its session.
func TestExitedRunKeepsSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.set(func() { f.host.failRm = true })
		f.host.ended["block:session:1"] <- 0
		waitEnded(t, s, "claude")
		f.host.check(t, 1, 1)

		f.host.set(func() { f.host.failRm = false })
		time.Sleep(runCheckInterval)
		synctest.Wait()
		f.host.check(t, 1, 0)
	})
}

func (f *restartFixture) exit(n, code int) {
	f.t.Helper()
	f.host.set(func() { clear(f.host.containers) }) // podman run --rm
	f.host.ended[fmt.Sprintf("block:session:%d", n)] <- code
}

func TestKeepOpen(t *testing.T) {
	// ended returns a server whose only run ended with code just now.
	ended := func(t *testing.T, code int) (f *restartFixture, s *Server, ctx context.Context, stop func()) {
		f = newRestartFixture(t) // keepOpen is 10m
		f.host.sessions["session:mine"] = true
		s, ctx, stop = f.start()
		f.run(ctx, s, 7)
		f.exit(1, code)
		waitEnded(t, s, "claude")
		f.checkFiles(1) // its saved run
		return f, s, ctx, stop
	}
	for name, test := range map[string]func(*testing.T){
		"closes on time": func(t *testing.T) {
			f, s, _, _ := ended(t, 0)
			if got := f.record(s); got.Status != "succeeded" || got.FinishedAt == nil {
				t.Errorf("record = %+v, want succeeded before the session closes", got)
			}
			time.Sleep(10*time.Minute - time.Second)
			f.host.check(t, 2, 0)
			time.Sleep(time.Second)
			synctest.Wait()
			f.host.check(t, 1, 0)
			f.checkFiles(0)
		},
		"failed run": func(t *testing.T) {
			f, s, _, _ := ended(t, 3)
			if got := f.record(s); got.Status != "failed" || got.ExitCode != 3 {
				t.Errorf("record = %+v, want failed with exit code 3", got)
			}
			f.host.check(t, 2, 0)
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			f.host.check(t, 1, 0)
		},
		"next run on the same issue": func(t *testing.T) {
			f, s, ctx, _ := ended(t, 0)
			time.Sleep(5 * time.Minute)
			if s.held("claude", "issue-7") || !s.schedules.begin("claude") {
				t.Error("no scheduled run can start on the issue while the last session is open")
			}
			f.run(ctx, s, 7)
			f.host.check(t, 3, 1)
			time.Sleep(5 * time.Minute)
			synctest.Wait()
			f.host.check(t, 2, 1)
			if !s.runs.isRunning("claude") {
				t.Error("the next run ended with the last session")
			}
			f.exit(2, 0)
			waitEnded(t, s, "claude")
		},
		"closed early by a person": func(t *testing.T) {
			f, _, _, _ := ended(t, 0)
			f.host.set(func() { delete(f.host.sessions, "session:1") })
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			f.host.check(t, 1, 0)
			f.checkFiles(0)
			if log := f.log.String(); strings.Contains(log, "level=ERROR") {
				t.Errorf("log = %s, want no error", log)
			}
		},
		"can't be closed at first": func(t *testing.T) {
			f, _, _, _ := ended(t, 0)
			f.host.set(func() { f.host.failKill = true })
			time.Sleep(10*time.Minute + time.Second)
			f.host.check(t, 2, 0)
			f.host.set(func() { f.host.failKill = false })
			time.Sleep(runCheckInterval)
			f.host.check(t, 1, 0)
			f.checkFiles(0)
		},
		"restart before the closing time": func(t *testing.T) {
			f, _, _, stop := ended(t, 0)
			stop()
			time.Sleep(4 * time.Minute)
			s, _, _ := f.start()
			if s.held("claude", "issue-7") || s.runs.isRunning("claude") {
				t.Error("the finished run holds up the next one")
			}
			time.Sleep(6*time.Minute - time.Second)
			f.host.check(t, 2, 0)
			time.Sleep(time.Second)
			synctest.Wait()
			f.host.check(t, 1, 0)
			f.checkFiles(0)
			if log := f.log.String(); strings.Contains(log, "interrupted by a restart") {
				t.Errorf("log = %s, want the finished run not interrupted", log)
			}
		},
		"restart after the closing time": func(t *testing.T) {
			f, _, _, stop := ended(t, 0)
			stop()
			time.Sleep(time.Hour)
			f.start()
			f.host.check(t, 1, 0)
			f.checkFiles(0)
		},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, test) })
	}
}

func TestKeepOpenZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.change = keepOpen("0s")
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.exit(1, 0)
		waitEnded(t, s, "claude")
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
}

// agy -p can ask and exit before anything looks at its question.
func TestExitedRunThatAskedCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, qIssue)
		f.write("questions/runs", askquestion.JSONFileName, fmt.Sprintf(askedDraft, "Which one?"))
		f.exit(1, 0)
		waitEnded(t, s, "claude")
		f.host.check(t, 0, 0)
		f.checkFiles(0)
		if posts := questionPosts(f.gh); len(posts) != 1 {
			t.Errorf("posts = %q, want the question", posts)
		}
	})
}

func TestFinishedAgentRestartsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t) // keepOpen is 10m
		f.poll = time.Second
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.write("finish", runner.FinishFileName, "1")
		time.Sleep(9 * time.Minute)
		f.write("finish", runner.FinishFileName, "again")
		time.Sleep(9 * time.Minute)
		f.host.check(t, 1, 1)
		time.Sleep(2 * time.Minute)
		waitEnded(t, s, "claude")
		f.host.check(t, 0, 0)
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
	})
}

// The person who started the run stopped waiting for it.
func TestCanceledRun(t *testing.T) {
	// canceled returns a server whose only run was canceled, before its microVM started when pulling is set.
	canceled := func(t *testing.T, pulling bool) (*restartFixture, *Server, context.Context) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		reqCtx, cancel := context.WithCancel(ctx)
		f.run(reqCtx, s, 7)
		if pulling {
			f.host.set(func() { clear(f.host.containers) })
		}
		cancel()
		waitEnded(t, s, "claude")
		f.checkFiles(1) // its saved run
		return f, s, ctx
	}
	for name, test := range map[string]func(*testing.T){
		"reaches its ttl": func(t *testing.T) {
			f, s, ctx := canceled(t, false)
			time.Sleep(59 * time.Minute)
			s.checkRuns(ctx)
			f.host.check(t, 1, 1)
			time.Sleep(2 * time.Minute)
			s.checkRuns(ctx)
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
		"microVM starts later": func(t *testing.T) {
			f, s, ctx := canceled(t, true)
			s.checkRuns(ctx)
			f.host.set(func() { f.host.containers[strings.TrimSuffix(filepath.Base(f.savedRun()), ".json")] = true })
			time.Sleep(61 * time.Minute)
			s.checkRuns(ctx)
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
		"agent exits later": func(t *testing.T) {
			f, s, ctx := canceled(t, false)
			f.host.set(func() { clear(f.host.containers) })
			s.checkRuns(ctx)
			f.host.check(t, 1, 0) // its output can still be read
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
		"session closed later": func(t *testing.T) {
			f, s, ctx := canceled(t, false)
			f.host.set(func() { clear(f.host.sessions) })
			s.checkRuns(ctx)
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
		"can't tell if the tab is open": func(t *testing.T) {
			f, s, ctx := canceled(t, false)
			f.host.set(func() { f.host.failLs = true })
			s.checkRuns(ctx)
			f.host.check(t, 1, 1)
			f.checkFiles(1)
		},
		"tab can't be closed at first": func(t *testing.T) {
			f, s, ctx := canceled(t, false)
			f.host.set(func() { f.host.failKill = true })
			time.Sleep(61 * time.Minute)
			s.checkRuns(ctx)
			f.host.check(t, 1, 1)
			f.checkFiles(1)
			f.host.set(func() { f.host.failKill = false })
			s.checkRuns(ctx)
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
		"restart": func(t *testing.T) {
			f, _, _ := canceled(t, false)
			f.start()
			f.host.check(t, 0, 0)
			f.checkFiles(0)
		},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, test) })
	}
}

func TestCleanUpKeepsOpenInteractive(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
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

				s, _, _ = f.start()
				f.host.check(t, 1, 1)
				if got := f.files(); !slices.Equal(got, before) {
					t.Errorf("files = %v, want %v", got, before)
				}
				if strings.Contains(f.log.String(), "interrupted by a restart") {
					t.Errorf("open interactive run logged as interrupted: %s", f.log.String())
				}

				// Once the person closes it, only its clone stays.
				f.host.set(func() {
					clear(f.host.sessions)
					f.host.ended["block:session:1"] <- 1
				})
				if legacy {
					f.start()
				} else {
					waitEnded(t, s, "claude")
				}
				f.host.check(t, 0, 0)
				if got := f.files(); !slices.Equal(got, []string{"claude/fix"}) {
					t.Errorf("files = %v, want only the clone", got)
				}
			})
		})
	}
}

func TestCleanUpUnreadable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
			if !s.held("claude", "issue-7") {
				t.Error("an issue whose agent may still be working isn't held")
			}
			if got := s.runs.running["claude"]; got != 1 {
				t.Errorf("%d runs picked up, want the one that can be read", got)
			}
		}
	})
}

func TestCleanUpStrays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
	})
}

func TestCleanUpUsageCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		a := s.Config.Agents["claude"]
		go func() { _, _ = s.checkGoogle(ctx, "claude", a.CLIs[0], []string{"agy"}, false, true) }()
		synctest.Wait()
		f.host.check(t, 1, 1)
		f.checkFiles(2)
		f.start()
		f.host.check(t, 0, 0)
		f.checkFiles(0)
	})
}

// A Rex server that isn't up yet, such as after a reboot, isn't a closed session.
func TestCleanUpRexUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
	})
}

func (f *restartFixture) record(s *Server) RunRecord {
	f.t.Helper()
	runs := s.runs.list()
	if len(runs) != 1 {
		f.t.Fatalf("%d runs, want 1", len(runs))
	}
	return runs[0]
}

// openedAgo makes the saved run's session as old as age.
func (f *restartFixture) openedAgo(age time.Duration) {
	f.t.Helper()
	file := f.savedRun()
	container := strings.TrimSuffix(filepath.Base(file), ".json")
	run, err := readRun(file, container)
	if err != nil {
		f.t.Fatal(err)
	}
	run.Wait.OpenedAt = time.Now().Add(-age)
	if err := statefile.WriteJSON(file, run, 0o700, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// write writes a file in the folder that root holds for the only run.
func (f *restartFixture) write(root, name, content string) {
	f.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.stateDir(), root, "*"))
	if err != nil || len(dirs) != 1 {
		f.t.Fatalf("folders in %s = %v, %v, want one", root, dirs, err)
	}
	if err := os.WriteFile(filepath.Join(dirs[0], name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestPickUpRun(t *testing.T) {
	for _, tt := range []struct {
		name   string
		crash  bool
		code   int
		status string
	}{
		{"succeeds after a crash", true, 0, "succeeded"},
		{"succeeds after a stop", false, 0, "succeeded"},
		{"fails", false, 3, "failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				s, ctx, stop := f.start()
				f.run(ctx, s, 7)
				before := f.record(s)
				if !tt.crash {
					stop()
					waitEnded(t, s, "claude")
				}

				s, _, _ = f.start()
				f.host.check(t, 1, 1)
				f.checkFiles(runFileCount)
				if got := f.record(s); got != before {
					t.Errorf("picked-up run = %+v, want %+v", got, before)
				}
				if s.schedules.begin("claude") {
					t.Error("a scheduled run can start next to the picked-up one")
				}

				f.host.set(func() { clear(f.host.containers) }) // podman run --rm
				f.host.ended["block:session:1"] <- tt.code
				waitEnded(t, s, "claude")
				if got := f.record(s); got.Status != tt.status || got.ExitCode != tt.code || got.Error != "" || got.FinishedAt == nil {
					t.Errorf("record = %+v, want %s with exit code %d", got, tt.status, tt.code)
				}
				f.checkFiles(1) // its saved run
				if log := f.log.String(); !strings.Contains(log, "picked-up run completed") || strings.Contains(log, "interrupted by a restart") {
					t.Errorf("log = %s, want the run completed and not interrupted", log)
				}
				if !s.schedules.begin("claude") {
					t.Error("no scheduled run can start once the picked-up one is over")
				}
			})
		})
	}
}

func TestPickUpRunThatEnded(t *testing.T) {
	for _, keep := range []string{"10m", "0s"} {
		keptOpen := keep != "0s"
		t.Run("keepOpen="+keep, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				f.change = keepOpen(keep)
				s, ctx, stop := f.start()
				f.run(ctx, s, 7)
				stop()
				waitEnded(t, s, "claude")
				f.host.set(func() {
					clear(f.host.containers)
					if !keptOpen {
						// Rex closes the block, and the exit code is lost.
						clear(f.host.ended)
					}
				})
				if keptOpen {
					f.host.ended["block:session:1"] <- 0
				}

				s, _, _ = f.start()
				waitEnded(t, s, "claude")
				got := f.record(s)
				if keptOpen {
					f.checkFiles(1) // its saved run
					f.host.check(t, 1, 0)
					if got.Status != "succeeded" {
						t.Errorf("record = %+v, want succeeded", got)
					}
					return
				}
				f.host.check(t, 0, 0)
				f.checkFiles(0)
				if got.Status != "failed" || got.ExitCode != 0 || !strings.Contains(got.Error, "result unknown") {
					t.Errorf("record = %+v, want failed with an unknown result", got)
				}
				if log := f.log.String(); !strings.Contains(log, "result unknown") {
					t.Errorf("unknown result not logged: %s", log)
				}
			})
		})
	}
}

// An hl-agentd that didn't save keepOpen saved closeAfter.
func TestPickUpRunSavedWithCloseAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")
		file := f.savedRun()
		run, err := readRun(file, strings.TrimSuffix(filepath.Base(file), ".json"))
		if err != nil {
			t.Fatal(err)
		}
		run.KeepOpen, run.Wait.CloseAfter = 0, 5*time.Minute
		if err := statefile.WriteJSON(file, run, 0o700, 0o600); err != nil {
			t.Fatal(err)
		}

		s, _, _ = f.start()
		f.exit(1, 0)
		waitEnded(t, s, "claude")
		time.Sleep(4 * time.Minute)
		f.host.check(t, 1, 0)
		time.Sleep(time.Minute)
		synctest.Wait()
		f.host.check(t, 0, 0)
	})
}

func TestPickUpClosesFinishedSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t) // keepOpen is 10m
		f.poll = time.Second
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")
		f.write("finish", runner.FinishFileName, "1")

		s, _, _ = f.start()
		time.Sleep(11 * time.Minute)
		waitEnded(t, s, "claude")
		f.host.check(t, 0, 0)
		f.checkFiles(0)
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
	})
}

const askedDraft = `{"question":"%s","options":["a","b"],"recommendation":1}`

func TestPickUpPostsQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.poll = time.Second
		s, ctx, stop := f.start()
		f.run(ctx, s, qIssue)
		stop()
		waitEnded(t, s, "claude")
		f.write("questions/runs", askquestion.JSONFileName, fmt.Sprintf(askedDraft, "Which one?"))

		s, _, _ = f.start()
		time.Sleep(2 * f.poll) // to post the question, then to close the session
		waitEnded(t, s, "claude")
		f.host.check(t, 0, 0)
		f.checkFiles(0)
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
		if posts := questionPosts(f.gh); len(posts) != 1 || !strings.Contains(posts[0], "Which one?") {
			t.Errorf("posts = %q, want the question", posts)
		}
	})
}

// The restart comes after the question was posted, and before its session was closed.
func TestPickUpRunThatAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		s.triggerPoll = time.Minute // the runner's stays an hour
		f.run(ctx, s, qIssue)
		f.write("questions/runs", askquestion.JSONFileName, fmt.Sprintf(askedDraft, "Which one?"))
		time.Sleep(s.triggerPoll)
		synctest.Wait()
		if qs := s.Questions.List("claude"); len(qs) != 1 || !qs[0].Posted() {
			t.Fatalf("questions before the restart = %+v, want one that's posted", qs)
		}
		stop()
		waitEnded(t, s, "claude")

		s, _, _ = f.start()
		f.host.check(t, 1, 1)
		f.host.ended["block:session:1"] <- 1
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
		if posts := questionPosts(f.gh); len(posts) != 1 {
			t.Errorf("%d posts, want 1: %q", len(posts), posts)
		}
	})
}

// The saved run is one that hl-agentd wrote before the reconciler watched its runs.
func TestPickUpQuestionSavedBeforeHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		f.run(ctx, s, qIssue)
		stop()
		waitEnded(t, s, "claude")
		f.write("questions/runs", askquestion.JSONFileName, fmt.Sprintf(askedDraft, "Which one?"))
		dirs, err := filepath.Glob(filepath.Join(f.stateDir(), "questions", "runs", "issue-42-*"))
		if err != nil || len(dirs) != 1 {
			t.Fatalf("question folders = %v, %v, want one", dirs, err)
		}

		file := f.savedRun()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var run struct {
			Agent         string    `json:"agent"`
			Label         string    `json:"label"`
			ContainerName string    `json:"containerName"`
			SessionID     string    `json:"sessionId"`
			WindowID      string    `json:"windowId"`
			StartedAt     time.Time `json:"startedAt"`
			Wait          struct {
				BlockID  string    `json:"blockId"`
				OpenedAt time.Time `json:"openedAt"`
			} `json:"wait"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatal(err)
		}
		old := fmt.Appendf(nil, `{"agent":%q,"repo":"example/app","label":%q,"issue":42,"containerName":%q,"sessionId":%q,"windowId":%q,"startedAt":%q,`+
			`"keepOpen":600000000000,"clone":true,"folders":[%q],`+
			`"wait":{"blockId":%q,"openedAt":%q,"ttl":3600000000000,"cli":"claude","questionDir":%q,"attemptKey":"claude example/app issue-42"}}`,
			run.Agent, run.Label, run.ContainerName, run.SessionID, run.WindowID, run.StartedAt.Format(time.RFC3339Nano),
			dirs[0], run.Wait.BlockID, run.Wait.OpenedAt.Format(time.RFC3339Nano), dirs[0])
		if err := os.WriteFile(file, old, 0o600); err != nil {
			t.Fatal(err)
		}

		s, _, _ = f.start()
		f.host.ended["block:session:1"] <- 1
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded: %s", got, f.log.String())
		}
		if posts := questionPosts(f.gh); len(posts) != 1 || !strings.Contains(posts[0], "Which one?") {
			t.Errorf("posts = %q, want the question", posts)
		}
		if _, err := os.Stat(dirs[0]); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("question folder is still there after the run: %v", err)
		}
	})
}

func TestPickUpNeverPostsToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		f.run(ctx, s, qIssue)
		stop()
		waitEnded(t, s, "claude")
		f.write("questions/runs", askquestion.JSONFileName, fmt.Sprintf(askedDraft, "Is ghs_0123456789abcdefghijABCDEFGHIJ012345 right?"))
		f.host.ended["block:session:1"] <- 0

		s, _, _ = f.start()
		waitEnded(t, s, "claude")
		if posts := questionPosts(f.gh); len(posts) != 0 {
			t.Errorf("posts = %q, want none", posts)
		}
		if log := f.log.String(); !strings.Contains(log, "contains the run's GitHub token") {
			t.Errorf("refused question not logged: %s", log)
		}
	})
}

func TestPickUpAudit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.paths = true
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")
		f.write("findings", reportfindings.JSONFileName, `{"findings":[{"id":"bug","title":"Bug","body":"It breaks."}]}`)
		f.host.ended["block:session:1"] <- 0

		s, _, _ = f.start()
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
		st, err := githubpaths.OpenStore(githubpaths.PathsFile(f.stateDir(), "claude"))
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := st.Get("example/app", "internal"); !ok || got.TreeSHA != "abc" || got.Commit != "commit-1" {
			t.Errorf("audit = %+v, %t, want tree abc from commit-1: %s", got, ok, f.log.String())
		}
	})
}

func TestPickUpCountsTTLFromStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t) // ttl is 1h
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")

		f.openedAgo(50 * time.Minute)
		f.host.set(func() { f.host.waitedFor = 0 })
		s, _, stop = f.start()
		var got time.Duration
		synctest.Wait()
		f.host.set(func() { got = f.host.waitedFor })
		if got != 10*time.Minute {
			t.Errorf("waits for %s, want the 10m that are left", got)
		}
		stop()
		waitEnded(t, s, "claude")

		f.openedAgo(2 * time.Hour)
		s, _, _ = f.start()
		time.Sleep(time.Second) // the shortest wait a picked-up run gets
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "failed" || got.ExitCode != 1 {
			t.Errorf("record = %+v, want failed with exit code 1", got)
		}
	})
}

func TestPickUpInteractive(t *testing.T) {
	for _, tt := range []struct {
		name string
		// down is how long hl-agentd is stopped.
		down     time.Duration
		noAgents bool
		failKill bool
	}{
		{name: "ttl passes after the restart", down: time.Minute},
		{name: "ttl passed before the restart", down: 2 * time.Hour},
		{name: "agent removed", down: time.Minute, noAgents: true},
		{name: "session can't be closed at first", down: time.Minute, failKill: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				s, ctx, stop := f.start()
				if _, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Label: "fix"}); err != nil {
					t.Fatal(err)
				}
				stop()
				waitEnded(t, s, "claude")
				time.Sleep(tt.down)

				f.noAgents = tt.noAgents
				s, ctx, _ = f.start()
				if tt.down < time.Hour {
					time.Sleep(50 * time.Minute)
					s.checkRuns(ctx)
					f.host.check(t, 1, 1)
				}
				f.host.set(func() { f.host.failKill = tt.failKill })
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				if tt.failKill {
					s.checkRuns(ctx)
					f.host.check(t, 1, 0)
					f.host.set(func() { f.host.failKill = false })
				}
				s.checkRuns(ctx)
				f.host.check(t, 0, 0)
				if got := f.files(); !slices.Equal(got, []string{"claude/fix"}) {
					t.Errorf("files = %v, want only the clone", got)
				}

				f.noAgents = false
				s, ctx, _ = f.start()
				rec, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Resume: "fix"})
				if err != nil || rec.Status != "running" || rec.SessionID != "session:2" {
					t.Errorf("resume = %+v, %v, want it running in a second session", rec, err)
				}
			})
		})
	}
}

func TestPickUpSealsConversations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.change = func(a *fleet.Agent) {
			a.CLIs[0].CLI, a.CLIs[0].Command = "agy", []string{"agy"}
		}
		s, ctx, stop := f.start()
		if _, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Label: "fix"}); err != nil {
			t.Fatal(err)
		}
		stop()
		waitEnded(t, s, "claude")
		is, err := s.loadInteractive("claude", "fix")
		if err != nil || is == nil || is.ConversationDir == "" {
			t.Fatalf("saved session = %+v, %v, want its conversations folder", is, err)
		}

		s, ctx, _ = f.start()
		if err := os.Chmod(is.ConversationDir, 0o777); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		s.checkRuns(ctx)
		waitEnded(t, s, "claude")
		if st, err := os.Stat(is.ConversationDir); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("conversations folder after the session = %v, %v, want mode 0700", st, err)
		}
	})
}

func TestPickUpUnknownAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")

		f.noAgents = true
		f.start()
		f.host.check(t, 0, 0)
		f.checkFiles(0)
		if log := f.log.String(); !strings.Contains(log, "run interrupted by a restart") || !strings.Contains(log, `unknown agent \"claude\"`) {
			t.Errorf("interrupted run not logged with its reason: %s", log)
		}
	})
}

func TestPickUpOutdatedAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")

		f.outdated = true
		s, ctx, _ = f.start()
		if !s.runs.isRunning("claude") {
			t.Error("run not picked up")
		}
		if _, err := s.Dispatch(ctx, DispatchRequest{Agent: "claude"}); !errors.Is(err, errUnknownAgent) {
			t.Errorf("Dispatch() err = %v, want %v", err, errUnknownAgent)
		}
		f.host.ended["block:session:1"] <- 0
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
	})
}

func TestPickUpOnceRexAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.set(func() { f.host.failLs = true })
		s, ctx, _ = f.start()
		s.checkRuns(ctx)
		f.host.check(t, 1, 1)
		if !s.held("claude", "issue-7") {
			t.Error("an issue whose agent may still be working isn't held")
		}

		f.host.set(func() { f.host.failLs = false })
		s.checkRuns(ctx)
		if s.held("claude", "issue-7") || !s.runs.isRunning("claude") {
			t.Error("run not picked up")
		}
		f.host.ended["block:session:1"] <- 0
		waitEnded(t, s, "claude")
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded", got)
		}
	})
}

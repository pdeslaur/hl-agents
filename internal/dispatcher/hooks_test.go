package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/skill"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// fakeHooks records how the runs it's part of end. Restored hooks are the same fake.
type fakeHooks struct {
	folder    string
	beforeErr error
	tools     []tool.Tool
	// done closes the run's tab once it's closed, and worked has the run be done with its work.
	done   chan struct{}
	worked bool

	mu   sync.Mutex
	ends []reconcile.End
	// folderGone is set when After ran without the folder.
	folderGone bool
	// ctxErr is the error of the context that After got.
	ctxErr   error
	restored int
	// tokens and lasts are what Watch and its stop got.
	tokens []string
	lasts  []bool
}

type fakeState struct {
	Fake string `json:"fakeFolder"`
}

func (f *fakeHooks) Before(context.Context) (reconcile.Extras, error) {
	if f.beforeErr != nil {
		return reconcile.Extras{}, f.beforeErr
	}
	return reconcile.Extras{
		Folders: []reconcile.Folder{{Name: "fake folder", HostPath: f.folder, GuestPath: "/fake"}},
		Env:     map[string]string{"FAKE": "yes"},
		Tools:   f.tools,
	}, os.MkdirAll(f.folder, 0o700)
}

func (f *fakeHooks) Watch(_ context.Context, guestToken string) (<-chan struct{}, func(bool) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, guestToken)
	return f.done, func(last bool) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lasts = append(f.lasts, last)
		return f.worked
	}
}

func (f *fakeHooks) checkWatched(t *testing.T, tokens []string, lasts []bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.tokens, tokens) || !slices.Equal(f.lasts, lasts) {
		t.Errorf("Watch got tokens %q and its stop got %v, want %q and %v", f.tokens, f.lasts, tokens, lasts)
	}
}

func (f *fakeHooks) After(ctx context.Context, end reconcile.End) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, end)
	f.ctxErr = ctx.Err()
	_, err := os.Stat(f.folder)
	f.folderGone = err != nil
}

func (f *fakeHooks) State() any { return fakeState{Fake: f.folder} }

func (f *fakeHooks) restore(_ string, _ fleet.Agent, _ string, _ int, state json.RawMessage) (reconcile.Hooks, error) {
	var saved fakeState
	if err := json.Unmarshal(state, &saved); err != nil {
		return nil, err
	}
	if saved.Fake != f.folder {
		return nil, errors.New("not the state that was saved: " + string(state))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored++
	return f, nil
}

func (f *fakeHooks) checkEnds(t *testing.T, want ...reconcile.End) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.ends, want) {
		t.Errorf("After was called with %+v, want %+v", f.ends, want)
	}
	if f.ctxErr != nil {
		t.Errorf("After got a context with error %v, want none", f.ctxErr)
	}
}

func TestHooksAfterRun(t *testing.T) {
	for _, tt := range []struct {
		name       string
		result     runner.RunResult
		runErr     error
		beforeErr  error
		mintErr    error
		worked     bool
		want       reconcile.Result
		wantExit   int
		wantStatus string
	}{
		{name: "success", want: reconcile.Succeeded, wantStatus: "succeeded"},
		{name: "failure", result: runner.RunResult{ExitCode: 3}, want: reconcile.Failed, wantExit: 3, wantStatus: "failed"},
		{name: "error", runErr: errors.New("timed out"), want: reconcile.Failed, wantStatus: "failed"},
		{name: "time limit", result: runner.RunResult{ExitCode: 1, TimedOut: true}, want: reconcile.Failed, wantExit: 1, wantStatus: "failed"},
		{name: "closed session", result: runner.RunResult{Closed: true, ExitCode: 1}, want: reconcile.Succeeded, wantExit: 1, wantStatus: "succeeded"},
		{name: "work done", worked: true, result: runner.RunResult{ExitCode: 1}, want: reconcile.Succeeded, wantExit: 1, wantStatus: "succeeded"},
		{name: "work done but not started", worked: true, runErr: runner.ErrNotStarted, want: reconcile.NotStarted, wantStatus: "failed"},
		{name: "not started", runErr: runner.ErrNotStarted, want: reconcile.NotStarted, wantStatus: "failed"},
		{name: "Before fails", beforeErr: errors.New("no disk"), want: reconcile.NotStarted, wantExit: 1, wantStatus: "failed"},
		{name: "setup fails before Before", mintErr: errors.New("no token"), want: reconcile.NotStarted, wantExit: 1, wantStatus: "failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := testAgent()
			agent.STSIdentity = "agents"
			agent.Prompt = "Work"
			agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
			s := newTestServer(t, t.TempDir(), "dev", agent)
			hooks := &fakeHooks{folder: filepath.Join(t.TempDir(), "fake"), beforeErr: tt.beforeErr, worked: tt.worked}
			s.GitHubAuth = &fakeMinter{token: "tok", err: tt.mintErr}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var req runner.RunRequest
			s.Runner = &fakeRunner{result: tt.result, err: tt.runErr, run: func(r runner.RunRequest) {
				req = r
				cancel() // as when the person who started the run stops waiting
			}}
			s.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) {
				return oneItem{Repo: "example/app", Label: "item-1", Hooks: hooks}, nil
			}

			rec, err := s.Reconcile(ctx, "dev", false)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Status != tt.wantStatus {
				t.Errorf("status = %s, want %s", rec.Status, tt.wantStatus)
			}
			want := reconcile.End{Result: tt.want, GuestToken: "tok", ExitCode: tt.wantExit, TimedOut: tt.result.TimedOut}
			if tt.mintErr != nil {
				want.GuestToken = ""
			}
			hooks.checkEnds(t, want)
			if tt.beforeErr != nil || tt.mintErr != nil {
				return
			}
			if m, ok := mountAt(req, "/fake"); !ok || m.HostPath != hooks.folder || m.ReadOnly || req.ExtraEnv["FAKE"] != "yes" {
				t.Errorf("mounts = %+v, env = %v, want the folder and variable from Before", req.Mounts, req.ExtraEnv)
			}
			if hooks.folderGone {
				t.Error("the folder was deleted before After")
			}
			if _, err := os.Stat(hooks.folder); !os.IsNotExist(err) {
				t.Errorf("folder is still there after the run: %v", err)
			}
		})
	}
}

func TestHooksGiveRunTool(t *testing.T) {
	s := newTestServer(t, t.TempDir(), "dev", testAgent())
	s.ToolBinary = "/opt/hl-agentd"
	fr := &fakeRunner{}
	s.Runner = fr
	hooks := &fakeHooks{
		folder: filepath.Join(t.TempDir(), "fake"),
		tools:  []tool.Tool{{Name: "fake_tool", Instructions: "Use the fake tool."}},
		done:   make(chan struct{}),
	}
	if _, err := s.Dispatch(t.Context(), DispatchRequest{Agent: "dev", Label: "item-1", hooks: hooks}); err != nil {
		t.Fatal(err)
	}
	req := fr.lastReq
	if !slices.ContainsFunc(req.Command, func(arg string) bool { return isMCPConfig(arg) && strings.Contains(arg, "fake_tool") }) ||
		!slices.Contains(req.Command, "Use the fake tool.") {
		t.Errorf("command = %q, want the tool from Before and its instructions", req.Command)
	}
	if m, ok := mountAt(req, tool.Binary); !ok || m.HostPath != s.ToolBinary {
		t.Errorf("mounts = %+v, want the tool binary", req.Mounts)
	}
	if req.Close != (<-chan struct{})(hooks.done) {
		t.Error("the run isn't closed by the channel from Watch")
	}
}

// failingCLI fails to build what its error is set for.
type failingCLI struct {
	harness.CLI
	command, files error
}

func (c failingCLI) Command(base []string, prompt string, o harness.Options) ([]string, error) {
	if c.command != nil {
		return nil, c.command
	}
	return c.CLI.Command(base, prompt, o)
}

func (c failingCLI) GuestFiles([]string, harness.Options) (map[string][]byte, error) {
	return nil, c.files
}

func TestSetupFailsAfterBefore(t *testing.T) {
	for name, cli := range map[string]failingCLI{
		"command":    {command: errors.New("bad command")},
		"guest file": {files: errors.New("bad file")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, t.TempDir(), "dev", testAgent())
			s.Runner = &fakeRunner{run: func(runner.RunRequest) { t.Error("the run started, want it to fail before") }}
			hooks := &fakeHooks{folder: filepath.Join(t.TempDir(), "fake")}
			p, err := s.prepare(t.Context(), DispatchRequest{Agent: "dev", Label: "item-1", hooks: hooks})
			if err != nil {
				t.Fatal(err)
			}
			cli.CLI = p.cli
			p.cli = cli
			s.execute(t.Context(), p)
			hooks.checkEnds(t, reconcile.End{Result: reconcile.NotStarted, ExitCode: 1})
			hooks.checkWatched(t, nil, nil)
			if hooks.folderGone {
				t.Error("the folder was missing in After, want Before to have created it")
			}
			if _, err := os.Stat(hooks.folder); !os.IsNotExist(err) {
				t.Errorf("folder is still there after the run: %v", err)
			}
		})
	}
}

// unsavedHooks have a state that can't be encoded once Before has run.
type unsavedHooks struct {
	*fakeHooks
	// failing is called when encoding is about to fail.
	failing func()
}

func (u unsavedHooks) State() any {
	if _, err := os.Stat(u.folder); err != nil {
		return u.fakeHooks.State()
	}
	u.failing()
	return make(chan int)
}

func TestLastSetupStepFails(t *testing.T) {
	stateDir := t.TempDir()
	agent := testAgent()
	agent.Skills = skill.Skills{"issue": {"SKILL.md": "Read the issue."}}
	s := newTestServer(t, stateDir, "dev", agent)
	s.Runner = &fakeRunner{run: func(runner.RunRequest) { t.Error("the run started, want it to fail before") }}
	left := func() map[string]int {
		counts := map[string]int{}
		for _, name := range []string{"finish", "skills", "files", "runs"} {
			entries, err := os.ReadDir(filepath.Join(stateDir, name))
			if err != nil {
				t.Fatal(err)
			}
			counts[name] = len(entries)
		}
		return counts
	}
	var before map[string]int
	hooks := &fakeHooks{folder: filepath.Join(t.TempDir(), "fake")}
	p, err := s.prepare(t.Context(), DispatchRequest{Agent: "dev", Label: "item-1", hooks: unsavedHooks{hooks, func() { before = left() }}})
	if err != nil {
		t.Fatal(err)
	}
	p.cli = fakeFilesCLI{CLI: p.cli, files: func(harness.Options) (map[string][]byte, error) {
		return map[string][]byte{"/etc/agent/extra.txt": []byte("hi")}, nil
	}}

	s.execute(t.Context(), p)

	if p.record.Status != "failed" || !strings.Contains(p.record.Error, "save the reconciler's state") {
		t.Errorf("status = %q, err = %q, want failed to save the reconciler's state", p.record.Status, p.record.Error)
	}
	if want := map[string]int{"finish": 1, "skills": 1, "files": 1, "runs": 1}; !maps.Equal(before, want) {
		t.Errorf("files before the last step = %v, want %v", before, want)
	}
	if got, want := left(), map[string]int{"finish": 0, "skills": 0, "files": 0, "runs": 0}; !maps.Equal(got, want) {
		t.Errorf("files after the run = %v, want %v", got, want)
	}
	hooks.checkEnds(t, reconcile.End{Result: reconcile.NotStarted, ExitCode: 1})
	hooks.checkWatched(t, nil, nil)
	if hooks.folderGone {
		t.Error("the reconciler's folder was deleted before After")
	}
	if _, err := os.Stat(hooks.folder); !os.IsNotExist(err) {
		t.Errorf("the reconciler's folder is still there after the run: %v", err)
	}
	if _, ok := s.paused("dev"); !ok {
		t.Error("the agent isn't paused, want it paused after a failed setup")
	}
	if s.runs.isRunning("dev") {
		t.Error("the agent still counts as running")
	}
}

func TestWatchAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHooksFixture(t)
		f.hooks.worked = true
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")
		f.hooks.checkWatched(t, []string{"tok-agents-for-claude"}, []bool{false})

		s, _, _ = f.start()
		f.host.ended["block:session:1"] <- 1
		waitEnded(t, s, "claude")
		f.hooks.checkWatched(t, []string{"tok-agents-for-claude", ""}, []bool{false, true})
		if got := f.record(s); got.Status != "succeeded" {
			t.Errorf("record = %+v, want succeeded: its work is done", got)
		}
		f.hooks.checkEnds(t, reconcile.End{Result: reconcile.Succeeded, ExitCode: 1})
	})
}

func newHooksFixture(t *testing.T) *restartFixture {
	f := newRestartFixture(t)
	f.hooks = &fakeHooks{folder: filepath.Join(f.dir, "fake")}
	return f
}

func TestHooksAfterRestart(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(f *restartFixture)
		exit   bool
		want   reconcile.Result
	}{
		{name: "picked up", change: func(*restartFixture) {}, exit: true, want: reconcile.Succeeded},
		{name: "session gone", change: func(f *restartFixture) { f.host.restartRex() }, want: reconcile.Failed},
		{name: "agent gone", change: func(f *restartFixture) { f.noAgents = true }, want: reconcile.Failed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newHooksFixture(t)
				s, ctx, stop := f.start()
				f.run(ctx, s, 7)
				stop()
				waitEnded(t, s, "claude")
				f.hooks.checkEnds(t) // hl-agentd is stopping

				tt.change(f)
				s, ctx, _ = f.start()
				if tt.exit {
					f.hooks.checkEnds(t)
					f.host.ended["block:session:1"] <- 0
					waitEnded(t, s, "claude")
				}
				s.checkRuns(ctx)
				f.hooks.checkEnds(t, reconcile.End{Result: tt.want})
				if f.hooks.folderGone {
					t.Error("the folder was deleted before After")
				}
				if _, err := os.Stat(f.hooks.folder); !os.IsNotExist(err) {
					t.Errorf("folder is still there after the run: %v", err)
				}
			})
		})
	}
}

// A run that can't be cleaned up at first has only ended once it is.
func TestHooksAfterCleanUpFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHooksFixture(t)
		s, ctx, _ := f.start()
		f.run(ctx, s, 7)
		f.host.set(func() { f.host.failKill = true })
		f.host.restartRex()
		s, ctx, _ = f.start()
		f.hooks.checkEnds(t)

		f.host.set(func() { f.host.failKill = false })
		s.checkRuns(ctx)
		s.checkRuns(ctx)
		f.hooks.checkEnds(t, reconcile.End{Result: reconcile.Failed})
	})
}

// hl-agentd stops while a run is being set up, and only its next start knows that it's over.
func TestHooksStopDuringSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHooksFixture(t)
		s, ctx, stop := f.start()
		s.GitHubAuth = minterFunc(func() (string, error) {
			stop()
			return "", context.Canceled
		})
		if _, err := s.Dispatch(ctx, DispatchRequest{Agent: "claude", Repo: "example/app", Label: "issue-7", hooks: f.hooks}); err != nil {
			t.Fatal(err)
		}
		f.hooks.checkEnds(t)

		f.start()
		f.hooks.checkEnds(t, reconcile.End{Result: reconcile.Failed})
	})
}

type minterFunc func() (string, error)

func (f minterFunc) Token(context.Context, githubauth.TokenRequest) (string, error) { return f() }

// The saved run is one from before reconcilers saved their own state. Its agent has another reconciler now.
func TestPickUpAuditSavedBeforeHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.paths = true
		s, ctx, stop := f.start()
		f.run(ctx, s, 7)
		stop()
		waitEnded(t, s, "claude")
		f.write("findings", reportfindings.JSONFileName, `{"findings":[{"id":"bug","title":"Bug","body":"It breaks."}]}`)
		f.host.ended["block:session:1"] <- 0

		file := f.savedRun()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var run struct {
			Wait struct {
				OpenedAt    json.RawMessage `json:"openedAt"`
				BlockID     string          `json:"blockId"`
				FindingsDir string          `json:"findingsDir"`
				PathWork    map[string]any  `json:"pathWork"`
			} `json:"wait"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatal(err)
		}
		if run.Wait.PathWork["treeSha"] != "abc" || !strings.HasPrefix(run.Wait.FindingsDir, filepath.Join(f.stateDir(), "findings")) {
			t.Fatalf("saved run = %s, want pathWork and findingsDir in wait", raw)
		}
		var all map[string]json.RawMessage
		if err := json.Unmarshal(raw, &all); err != nil {
			t.Fatal(err)
		}
		all["wait"] = json.RawMessage(`{"blockId":"` + run.Wait.BlockID + `","openedAt":` + string(run.Wait.OpenedAt) + `,"ttl":3600000000000,` +
			`"cli":"claude","findingsDir":"` + run.Wait.FindingsDir + `",` +
			`"pathWork":{"path":"internal","treeSha":"abc","commit":"commit-1"},"attemptKey":"claude example/app issue-7"}`)
		if raw, err = json.Marshal(all); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		f.change = func(a *fleet.Agent) {
			a.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
		}
		s, _, _ = f.start()
		waitEnded(t, s, "claude")
		if issues := f.gh.Issues(); !slices.ContainsFunc(issues, func(i githubtest.Issue) bool { return i.Title == "Bug" }) {
			t.Errorf("issues = %+v, want one with title Bug: %s", issues, f.log.String())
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

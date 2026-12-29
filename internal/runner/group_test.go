package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// tabRex plays a Rex server whose sessions have tabs. Processes run until their tab closes.
type tabRex struct {
	mu            sync.Mutex
	n             int
	sessions      map[string]*tabSession
	closed        map[string]chan struct{} // by block
	failWindowNew bool
	// missing is a program that Rex can't start.
	missing string
}

type tabSession struct {
	name string
	tabs []string
	// names are those of tabs.
	names  []string
	active string
}

func newTabRex() *tabRex {
	return &tabRex{sessions: map[string]*tabSession{}, closed: map[string]chan struct{}{}}
}

func (f *tabRex) open(s *tabSession, name string) (window, block string) {
	f.n++
	window, block = fmt.Sprintf("window:%d", f.n), fmt.Sprintf("block:window:%d", f.n)
	s.tabs, s.names = append(s.tabs, window), append(s.names, name)
	f.closed[block] = make(chan struct{})
	return window, block
}

func (f *tabRex) exec(ctx context.Context, _ string, args ...string) ([]byte, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	gone := func() ([]byte, int, error) { return nil, 3, errors.New("not found") }
	switch args[0] {
	case "new":
		if strings.ContainsFunc(args[1], unicode.IsControl) || utf8.RuneCountInString(args[1]) > 128 {
			return nil, 2, errors.New("bad label")
		}
		if f.missing != "" && flag("--") == f.missing {
			return nil, 1, errors.New("no such file or directory")
		}
		s := &tabSession{name: args[1]}
		id := fmt.Sprintf("session:%d", f.n+1)
		f.sessions[id] = s
		window, block := f.open(s, flag("--window"))
		s.active = window
		return fmt.Appendf(nil, `{"session_id":%q,"initial_windows":[{"window_id":%q,"block_ids":[%q]}]}`, id, window, block), 0, nil
	case "wait":
		closed := f.closed[args[len(args)-1]]
		f.mu.Unlock()
		defer f.mu.Lock()
		select {
		case <-closed:
			return nil, 1, errors.New("block closed")
		case <-ctx.Done():
			return nil, 1, ctx.Err()
		}
	case "kill":
		s := f.sessions[args[1]]
		if s == nil {
			return gone()
		}
		for _, w := range s.tabs {
			close(f.closed["block:"+w])
		}
		delete(f.sessions, args[1])
		return nil, 0, nil
	case "ls":
		var ids []string
		for id := range f.sessions {
			ids = append(ids, fmt.Sprintf(`{"session_id":%q}`, id))
		}
		return []byte(`{"sessions":[` + strings.Join(ids, ",") + `]}`), 0, nil
	case "window":
		s := f.sessions[flag("-s")]
		if args[1] == "new" && f.failWindowNew {
			return nil, 1, errors.New("rex is busy")
		}
		if s == nil {
			return gone()
		}
		switch args[1] {
		case "new":
			window, block := f.open(s, args[2])
			if !slices.Contains(args, "--focus=false") {
				s.active = window
			}
			return fmt.Appendf(nil, `{"window_id":%q,"block_ids":[%q]}`, window, block), 0, nil
		case "close":
			i := slices.Index(s.tabs, args[len(args)-1])
			if i < 0 {
				return gone()
			}
			close(f.closed["block:"+s.tabs[i]])
			s.tabs, s.names = slices.Delete(s.tabs, i, i+1), slices.Delete(s.names, i, i+1)
			return nil, 0, nil
		case "ls":
			var ids []string
			for _, w := range s.tabs {
				ids = append(ids, fmt.Sprintf(`{"window_id":%q}`, w))
			}
			return []byte(`{"windows":[` + strings.Join(ids, ",") + `]}`), 0, nil
		}
	}
	return nil, 1, fmt.Errorf("unexpected command %q", args)
}

// layout lists each open session as "name: tab, tab".
func (f *tabRex) layout() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sessions {
		out = append(out, s.name+": "+strings.Join(s.names, ", "))
	}
	slices.Sort(out)
	return out
}

func (f *tabRex) check(t *testing.T, want ...string) {
	t.Helper()
	if got := f.layout(); !slices.Equal(got, want) {
		t.Errorf("open sessions = %q, want %q", got, want)
	}
}

// groupRunner is a runner on f. One with the same groups file acts as a restart.
func groupRunner(f *tabRex, groupsFile string) *RexKrunRunner {
	return &RexKrunRunner{Exec: f.exec, GroupsFile: groupsFile, Poll: time.Millisecond}
}

type groupRun struct {
	tab Tab
	// finish has the agent be done, and returns once Run did.
	finish func() RunResult
}

// startRun returns once the run's tab is open.
func startRun(t *testing.T, r *RexKrunRunner, g *Group) groupRun {
	t.Helper()
	opened, done, results := make(chan Tab, 1), make(chan struct{}), make(chan RunResult, 1)
	stopped := make(chan struct{})
	t.Cleanup(func() { <-stopped })
	go func() {
		defer close(stopped)
		res, err := r.Run(t.Context(), RunRequest{
			Label: "issue-118", Image: "img", KeepOpen: time.Minute, Group: g, Close: done,
			OnStart: func(tab Tab) { opened <- tab },
		})
		if err != nil {
			t.Errorf("Run: %v", err)
			close(opened)
		}
		results <- res
	}()
	return groupRun{tab: <-opened, finish: func() RunResult {
		close(done)
		return <-results
	}}
}

func issueGroup(tab string) *Group {
	return &Group{Key: "example/app #118", Name: "app #118", Title: "Fix login", Tab: tab}
}

func TestGroupedRunsShareSession(t *testing.T) {
	f := newTabRex()
	r := groupRunner(f, filepath.Join(t.TempDir(), "sessions.json"))
	worker := startRun(t, r, issueGroup("worker"))
	reviewer := startRun(t, r, issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: worker, reviewer")
	if got := f.sessions[worker.tab.SessionID].active; got != worker.tab.WindowID {
		t.Errorf("active tab = %s, want still %s", got, worker.tab.WindowID)
	}

	if res := worker.finish(); !res.Closed || res.WindowID != worker.tab.WindowID {
		t.Errorf("result = %+v, want closed in %s", res, worker.tab.WindowID)
	}
	f.check(t, "app #118 Fix login: reviewer")
	for tab, want := range map[Tab]bool{worker.tab: false, reviewer.tab: true} {
		if open, err := r.TabOpen(t.Context(), tab); err != nil || open != want {
			t.Errorf("TabOpen(%+v) = %t, %v, want %t", tab, open, err, want)
		}
	}

	reviewer.finish()
	f.check(t)
	if err := r.CloseTab(t.Context(), reviewer.tab); err != nil {
		t.Errorf("CloseTab of a closed tab = %v, want no error", err)
	}
}

func TestGroupedRunsStartTogether(t *testing.T) {
	f := newTabRex()
	r := groupRunner(f, filepath.Join(t.TempDir(), "sessions.json"))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { startRun(t, r, issueGroup("worker")) })
	}
	wg.Wait()
	f.check(t, "app #118 Fix login: "+strings.Repeat("worker, ", 7)+"worker")
}

func TestGroupedRunJoinsAfterRestart(t *testing.T) {
	f := newTabRex()
	file := filepath.Join(t.TempDir(), "sessions.json")
	startRun(t, groupRunner(f, file), issueGroup("worker"))
	startRun(t, groupRunner(f, file), issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: worker, reviewer")
}

func TestGroupedRunReplacesGoneSession(t *testing.T) {
	f := newTabRex()
	r := groupRunner(f, filepath.Join(t.TempDir(), "sessions.json"))
	startRun(t, r, issueGroup("worker")).finish()
	f.check(t)

	pr := issueGroup("fixer")
	pr.Title, pr.TitleIsFallback = "fix(login): retry", true
	startRun(t, r, pr)
	f.check(t, "app #118 Fix login: fixer")
}

func TestGroupedRunUsesFallbackTitle(t *testing.T) {
	f := newTabRex()
	pr := issueGroup("fixer")
	pr.TitleIsFallback = true
	startRun(t, groupRunner(f, filepath.Join(t.TempDir(), "sessions.json")), pr)
	f.check(t, "app #118 Fix login: fixer")
}

func TestGroupedRunCleansTitle(t *testing.T) {
	f := newTabRex()
	g := issueGroup("worker")
	g.Title = "Fix\n\x1b[31mlogin\t\u202enow " + strings.Repeat("é", 300)
	startRun(t, groupRunner(f, filepath.Join(t.TempDir(), "sessions.json")), g)
	got := f.layout()
	if len(got) != 1 || !strings.HasPrefix(got[0], "app #118 Fix [31mlogin now éé") {
		t.Errorf("open sessions = %q, want one with a clean title", got)
	}
}

func TestGroupingFails(t *testing.T) {
	t.Run("saved sessions can't be read", func(t *testing.T) {
		f := newTabRex()
		file := filepath.Join(t.TempDir(), "sessions.json")
		if err := os.WriteFile(file, []byte("oops"), 0o600); err != nil {
			t.Fatal(err)
		}
		run := startRun(t, groupRunner(f, file), issueGroup("worker"))
		f.check(t, "issue-118: ")
		run.finish()
		f.check(t)
	})
	t.Run("tab can't be opened", func(t *testing.T) {
		f := newTabRex()
		r := groupRunner(f, filepath.Join(t.TempDir(), "sessions.json"))
		startRun(t, r, issueGroup("worker"))
		f.failWindowNew = true
		run := startRun(t, r, issueGroup("reviewer"))
		f.check(t, "app #118 Fix login: worker", "issue-118: ")
		run.finish()
		f.check(t, "app #118 Fix login: worker")
	})
}

func TestGroupsFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	run := startRun(t, groupRunner(newTabRex(), file), issueGroup("worker"))
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]struct{ SessionID string }
	if err := json.Unmarshal(raw, &saved); err != nil || saved["example/app #118"].SessionID != run.tab.SessionID {
		t.Errorf("saved sessions = %s, %v, want %s for the group", raw, err, run.tab.SessionID)
	}
}

func overviewRunner(t *testing.T, f *tabRex) *RexKrunRunner {
	r := groupRunner(f, filepath.Join(t.TempDir(), "sessions.json"))
	r.Overview = func(key string) []string { return []string{"/bin/hl-agentctl", "watch", key} }
	return r
}

// closeOverview has a person close the Overview, the first tab of the session.
func (f *tabRex) closeOverview(t *testing.T, sessionID string) {
	t.Helper()
	if _, _, err := f.exec(t.Context(), "rex", "window", "close", "-s", sessionID, f.sessions[sessionID].tabs[0]); err != nil {
		t.Fatalf("close Overview: %v", err)
	}
}

func TestOverviewIsFirstTab(t *testing.T) {
	f := newTabRex()
	var overview []string
	r := overviewRunner(t, f)
	r.Exec = func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
		if args[0] == "new" {
			overview = args[slices.Index(args, "--")+1:]
		}
		return f.exec(ctx, name, args...)
	}
	worker := startRun(t, r, issueGroup("worker"))
	reviewer := startRun(t, r, issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: Overview, worker, reviewer")
	if want := []string{"/bin/hl-agentctl", "watch", "example/app #118"}; !slices.Equal(overview, want) {
		t.Errorf("Overview runs %q, want %q", overview, want)
	}
	if s := f.sessions[worker.tab.SessionID]; s.active != s.tabs[0] {
		t.Errorf("active tab = %s, want still the Overview, %s", s.active, s.tabs[0])
	}

	worker.finish()
	reviewer.finish()
	f.check(t, "app #118 Fix login: Overview")
	startRun(t, r, issueGroup("fixer"))
	f.check(t, "app #118 Fix login: Overview, fixer")
}

func TestOverviewClosed(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	worker := startRun(t, r, issueGroup("worker"))
	f.closeOverview(t, worker.tab.SessionID)
	reviewer := startRun(t, r, issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: worker, reviewer")

	worker.finish()
	reviewer.finish()
	f.check(t)
	startRun(t, r, issueGroup("fixer"))
	f.check(t, "app #118 Fix login: Overview, fixer")
}

func TestOverviewCannotStart(t *testing.T) {
	f := newTabRex()
	f.missing = "/bin/hl-agentctl"
	r := overviewRunner(t, f)
	startRun(t, r, issueGroup("worker"))
	startRun(t, r, issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: worker, reviewer")
}

func TestOverviewClosesWhenRunCannotJoin(t *testing.T) {
	f := newTabRex()
	f.failWindowNew = true
	r := overviewRunner(t, f)
	startRun(t, r, issueGroup("worker"))
	f.check(t, "issue-118: ")

	f.failWindowNew = false
	startRun(t, r, issueGroup("reviewer"))
	f.check(t, "app #118 Fix login: Overview, reviewer", "issue-118: ")
}

func TestOverviewClosesWhenRunIsCanceled(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	r.Exec = func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
		if args[0] == "window" && args[1] == "new" {
			cancel()
		}
		if ctx.Err() != nil {
			return nil, 1, ctx.Err()
		}
		return f.exec(ctx, name, args...)
	}
	if _, err := r.Run(ctx, RunRequest{Label: "issue-118", Image: "img", Group: issueGroup("worker")}); err == nil {
		t.Error("Run of a canceled run = no error, want one")
	}
	f.check(t)
}

func TestOverviewOpensOnceForRunsTogether(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { startRun(t, r, issueGroup("worker")) })
	}
	wg.Wait()
	f.check(t, "app #118 Fix login: Overview, worker, worker")
}

// windowRunner fails the test when it runs anything but window close and window ls, such as kill.
func windowRunner(t *testing.T, closeCode, lsCode int, windows string) *RexKrunRunner {
	exit := func(code int, out string) ([]byte, int, error) {
		if code != 0 {
			return nil, code, fmt.Errorf("exit status %d", code)
		}
		return []byte(out), 0, nil
	}
	return &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		switch strings.Join(args, " ") {
		case "window close -s s w":
			return exit(closeCode, "")
		case "window ls -s s --json":
			return exit(lsCode, windows)
		}
		t.Errorf("unexpected command %q", args)
		return nil, 1, errors.New("unexpected command")
	}}
}

const (
	tabAndOther = `{"windows":[{"window_id":"w"},{"window_id":"other"}]}`
	onlyOther   = `{"windows":[{"window_id":"other"}]}`
)

func TestCloseTab(t *testing.T) {
	for _, tt := range []struct {
		name              string
		closeCode, lsCode int
		windows           string
		wantErr           bool
	}{
		{name: "still open", closeCode: 1, windows: tabAndOther, wantErr: true},
		{name: "closed despite the error", closeCode: 1, windows: onlyOther},
		{name: "already gone", closeCode: 3, windows: onlyOther},
		{name: "session gone", closeCode: 1, lsCode: 3},
		{name: "can't close or list", closeCode: 1, lsCode: 1, wantErr: true},
		{name: "can't list", lsCode: 1, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := windowRunner(t, tt.closeCode, tt.lsCode, tt.windows)
			if err := r.CloseTab(t.Context(), Tab{SessionID: "s", WindowID: "w"}); (err != nil) != tt.wantErr {
				t.Errorf("CloseTab = %v, want error %t", err, tt.wantErr)
			}
		})
	}
}

func TestTabOpen(t *testing.T) {
	for _, tt := range []struct {
		name          string
		lsCode        int
		windows       string
		want, wantErr bool
	}{
		{name: "open", windows: tabAndOther, want: true},
		{name: "closed", windows: onlyOther},
		{name: "session gone", lsCode: 3},
		{name: "can't list", lsCode: 1, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := windowRunner(t, 0, tt.lsCode, tt.windows)
			open, err := r.TabOpen(t.Context(), Tab{SessionID: "s", WindowID: "w"})
			if open != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("TabOpen = %t, %v, want %t, error %t", open, err, tt.want, tt.wantErr)
			}
		})
	}
}

func alwaysIdle() bool { return true }

func TestCloseGroup(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	startRun(t, r, issueGroup("worker")).finish()
	other := &Group{Key: "example/app audits", Name: "app audits", Tab: "auditor"}
	startRun(t, r, other).finish()

	if closed, err := r.CloseGroup(t.Context(), "example/app #118", func() bool { return false }); err != nil || closed {
		t.Errorf("CloseGroup of a group in use = %t, %v, want false", closed, err)
	}
	f.check(t, "app #118 Fix login: Overview", "app audits: Overview")
	if closed, err := r.CloseGroup(t.Context(), "example/app #118", alwaysIdle); err != nil || !closed {
		t.Errorf("CloseGroup = %t, %v, want true", closed, err)
	}
	f.check(t, "app audits: Overview")
	if keys, err := r.OpenGroups(t.Context()); err != nil || !slices.Equal(keys, []string{other.Key}) {
		t.Errorf("OpenGroups = %q, %v, want only %q", keys, err, other.Key)
	}
	if closed, err := r.CloseGroup(t.Context(), "example/app #118", alwaysIdle); err != nil || closed {
		t.Errorf("CloseGroup of a closed group = %t, %v, want false", closed, err)
	}
}

func TestOpenGroupsLeavesOutClosedSession(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	run := startRun(t, r, issueGroup("worker"))
	run.finish()
	if err := r.closeSession(t.Context(), run.tab.SessionID); err != nil {
		t.Fatal(err)
	}
	if keys, err := r.OpenGroups(t.Context()); err != nil || len(keys) != 0 {
		t.Errorf("OpenGroups = %q, %v, want none", keys, err)
	}
}

func TestRunThatJoinsClosingGroupGetsNewSession(t *testing.T) {
	f := newTabRex()
	r := overviewRunner(t, f)
	first := startRun(t, r, issueGroup("worker"))
	first.finish()

	joined := make(chan groupRun, 1)
	closed, err := r.CloseGroup(t.Context(), "example/app #118", func() bool {
		go func() { joined <- startRun(t, r, issueGroup("fixer")) }()
		return true
	})
	if err != nil || !closed {
		t.Errorf("CloseGroup = %t, %v, want true", closed, err)
	}
	if run := <-joined; run.tab.SessionID == first.tab.SessionID {
		t.Errorf("session = %s, want a new one", run.tab.SessionID)
	}
	f.check(t, "app #118 Fix login: Overview, fixer")
}

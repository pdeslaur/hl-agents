package dispatcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const repoKey = "example/app"

// closerFixture is a restartFixture whose runs share a session, next to one that hl-agentd didn't open.
type closerFixture struct {
	*restartFixture
	s   *Server
	ctx context.Context
	// setUp, when set, changes each server before it starts closing sessions.
	setUp func(*Server)
}

func newCloserFixture(t *testing.T, key string) *closerFixture {
	f := &closerFixture{restartFixture: newRestartFixture(t)}
	f.group = &runner.Group{Key: key, Name: "app", Tab: "claude"}
	f.host.sessions["session:mine"] = true
	return f
}

func (f *closerFixture) restart() {
	f.t.Helper()
	f.s, f.ctx, _ = f.start()
	if f.setUp != nil {
		f.setUp(f.s)
	}
	f.s.StartGroupCloser(f.ctx)
}

// startRun starts the first run, in a session with an Overview.
func (f *closerFixture) startRun() {
	f.t.Helper()
	f.run(f.ctx, f.s, qIssue)
	f.host.set(func() { f.host.windows["window:overview"] = fakeWindow{session: "session:1"} })
}

// finishedRun has one run end, and waits until its tab is closed.
func (f *closerFixture) finishedRun() {
	f.t.Helper()
	f.restart()
	f.startRun()
	f.exit(1, 0)
	time.Sleep(11 * time.Minute) // keepOpen is 10m
	f.checkWindows("window:overview")
}

func (f *closerFixture) checkAfter(d time.Duration, open bool) {
	f.t.Helper()
	time.Sleep(d)
	synctest.Wait()
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	if got := f.host.sessions["session:1"]; got != open {
		f.t.Fatalf("shared session open = %t, want %t", got, open)
	}
	if !f.host.sessions["session:mine"] {
		f.t.Error("closed a session that hl-agentd didn't open")
	}
}

func (f *closerFixture) checkRunCount(want int) {
	f.t.Helper()
	if got := groupRuns(f.t, f.s, f.group.Key).Runs; len(got) != want {
		f.t.Errorf("runs of group = %+v, want %d", got, want)
	}
}

func TestSessionClosesAfterItsLastTab(t *testing.T) {
	for _, tt := range []struct{ name, key string }{
		{"repository", repoKey},
		{"issue from before the update", "example/app #42"},
		{"pull request from before the update", "example/app PR #156"},
		{"audits from before the update", "example/app audits"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCloserFixture(t, tt.key)
				f.finishedRun() // its tab closed a minute ago
				asked := len(f.gh.Requests())
				f.checkAfter(58*time.Minute, true)
				f.checkRunCount(1)
				f.checkAfter(closeGroupsInterval+2*time.Minute, false)
				f.checkRunCount(0)
				if got := f.gh.Requests()[asked:]; len(got) != 0 {
					t.Errorf("requests to GitHub = %+v, want none", got)
				}
			})
		})
	}
}

func TestSecondRunKeepsSessionOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.finishedRun()
		f.checkAfter(30*time.Minute, true)
		f.run(f.ctx, f.s, qIssue)
		f.host.ended["block:2"] <- 0
		f.checkAfter(69*time.Minute, true) // keepOpen is 10m
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestInterruptedRunCountsFromItsCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.restart()
		f.startRun()
		f.checkAfter(30*time.Minute, true)
		f.host.restartRex()
		f.restart()
		f.checkWindows("window:overview")
		f.checkAfter(59*time.Minute, true)
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestSessionClosesAnHourAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.finishedRun()
		f.checkAfter(30*time.Minute, true)
		f.restart()
		f.checkAfter(59*time.Minute, true)
		f.checkRunCount(1)
		f.checkAfter(closeGroupsInterval+time.Minute, false)
		f.checkRunCount(0)
	})
}

func TestSessionWithOpenTabStaysOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.change = func(a *fleet.Agent) { a.TTL, a.KeepOpen = "5h", "2h" }
		f.restart()
		f.startRun()
		f.checkAfter(3*time.Hour, true)
		f.restart() // picks the run up
		f.checkAfter(time.Hour, true)
		f.exit(1, 0)
		f.checkAfter(110*time.Minute, true)
		f.checkWindows("window:1", "window:overview")
		f.checkAfter(69*time.Minute, true) // the tab closed after 10m
		f.checkWindows("window:overview")
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestSessionClosedByPersonStaysClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.finishedRun()
		f.host.set(func() {
			delete(f.host.sessions, "session:1")
			delete(f.host.windows, "window:overview")
		})
		f.checkAfter(2*time.Hour, false)
		f.host.check(t, 1, 0)
		f.checkRunCount(1)

		f.run(f.ctx, f.s, qIssue)
		f.host.check(t, 2, 1)
		f.checkRunCount(2)
	})
}

func TestSessionStaysOpenWhenSavedRunCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.finishedRun()
		file := filepath.Join(f.stateDir(), "runs", "hl-agents-claude-issue-42.json")
		if err := os.WriteFile(file, []byte("oops"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.restart()
		f.checkAfter(3*time.Hour, true)
	})
}

func TestClosingSessionFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.finishedRun()
		f.host.set(func() { f.host.failKill = true })
		f.checkAfter(2*time.Hour, true)
		f.checkRunCount(1)
		if n := strings.Count(f.log.String(), "can't close idle shared session"); n != 1 {
			t.Errorf("failure logged %d times, want once: %s", n, f.log.String())
		}
		f.host.set(func() { f.host.failKill = false })
		f.checkAfter(closeGroupsInterval, false)
		f.checkRunCount(0)
	})
}

func TestRunThatStartsWhileSessionClosesStaysListed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, repoKey)
		f.setUp = func(s *Server) {
			closeGroup := s.CloseGroup
			s.CloseGroup = func(ctx context.Context, key string, idle func() bool) (bool, error) {
				closed, err := closeGroup(ctx, key, idle)
				f.run(f.ctx, s, qIssue)
				return closed, err
			}
		}
		f.finishedRun()
		f.checkAfter(66*time.Minute, false)
		f.host.check(t, 2, 1)
		checkGroupRun(t, groupRuns(t, f.s, repoKey), "running", "")
	})
}

package dispatcher

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const issueKey = "example/app #42"

// closerFixture is a restartFixture whose runs share a session, next to one
// that hl-agentd didn't open.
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

func (f *closerFixture) closeItem(item githubtest.Issue) {
	item.State, item.ClosedAt = "closed", time.Now()
	f.gh.AddIssue(item)
}

func (f *closerFixture) closeIssue() { f.closeItem(githubtest.Issue{Number: qIssue}) }

// checkAfter checks whether the shared session is open once d has passed.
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

func TestSessionClosesAfterItsWork(t *testing.T) {
	for _, tt := range []struct {
		name, key string
		item      githubtest.Issue
	}{
		{"issue", issueKey, githubtest.Issue{Number: qIssue}},
		{"closed pull request", "example/app PR #156", githubtest.Issue{Number: 156, IsPullRequest: true}},
		{"merged pull request", "example/app PR #156", githubtest.Issue{Number: 156, IsPullRequest: true, MergedAt: time.Now()}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCloserFixture(t, tt.key)
				f.gh.AddIssue(tt.item)
				f.finishedRun()
				f.checkAfter(2*time.Hour, true)
				f.closeItem(tt.item)
				f.checkAfter(59*time.Minute, true)
				f.checkRunCount(1)
				f.checkAfter(closeGroupsInterval+time.Minute, false)
				f.checkRunCount(0)
			})
		})
	}
}

func TestAuditSessionClosesAfterLastAudit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, "example/app audits")
		f.finishedRun()
		f.checkAfter(30*time.Minute, true)
		f.run(f.ctx, f.s, qIssue)
		f.host.ended["block:2"] <- 0
		f.checkAfter(59*time.Minute, true)
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestInterruptedAuditCountsFromItsStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, "example/app audits")
		f.restart()
		f.startRun()
		f.checkAfter(30*time.Minute, true)
		f.host.restartRex()
		f.restart()
		f.checkAfter(29*time.Minute, true)
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestSessionClosesAfterRestart(t *testing.T) {
	for _, tt := range []struct {
		name string
		// down is how long hl-agentd is down once the issue is closed.
		down, left time.Duration
	}{
		{"within the hour", 30 * time.Minute, 29 * time.Minute},
		{"after the hour", 2 * time.Hour, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCloserFixture(t, issueKey)
				var stop func()
				f.s, f.ctx, stop = f.start()
				f.startRun()
				f.exit(1, 0)
				time.Sleep(11 * time.Minute)
				f.closeIssue()
				stop()
				f.checkAfter(tt.down, true)
				f.restart()
				f.checkAfter(tt.left, true)
				f.checkAfter(closeGroupsInterval+time.Minute, false)
			})
		})
	}
}

func TestReopenedIssueKeepsSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.closeIssue()
		f.checkAfter(50*time.Minute, true)
		f.gh.AddIssue(githubtest.Issue{Number: qIssue})
		f.checkAfter(3*time.Hour, true)
		f.closeIssue()
		f.checkAfter(59*time.Minute, true)
		f.checkAfter(closeGroupsInterval+time.Minute, false)
	})
}

func TestSessionWithOpenTabStaysOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.change = func(a *fleet.Agent) { a.TTL, a.KeepOpen = "5h", "2h" }
		f.restart()
		f.startRun()
		f.closeIssue()
		f.checkAfter(3*time.Hour, true)
		f.restart() // picks the run up
		f.checkAfter(time.Hour, true)
		f.exit(1, 0)
		f.checkAfter(110*time.Minute, true)
		f.checkWindows("window:1", "window:overview")
		f.checkAfter(10*time.Minute+closeGroupsInterval, false)
	})
}

func TestSessionStaysOpenWhenGitHubFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.closeIssue()
		f.gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: qIssuePath, Times: 36}) // 3h of checks
		f.checkAfter(170*time.Minute, true)
		if n := strings.Count(f.log.String(), "can't close session"); n != 1 {
			t.Errorf("failure logged %d times, want once: %s", n, f.log.String())
		}
		f.checkAfter(20*time.Minute, false)
	})
}

// addRun adds a later run of agent to the list of the group.
func (f *closerFixture) addRun(agent string) {
	f.s.updateGroup(f.ctx, f.group.Key, func(g *GroupRuns) {
		g.setRun(RunRecord{Agent: agent, Status: "succeeded", ContainerName: agent, StartedAt: time.Now()})
	})
}

type denyMinter struct{ denied string }

func (m denyMinter) Token(ctx context.Context, repo, identity string) (string, error) {
	if identity == m.denied {
		return "", errors.New("octo-sts 403")
	}
	return identMinter{}.Token(ctx, repo, identity)
}

func TestClosingUsesAnyAgentOfTheGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.setUp = func(s *Server) {
			reviewer := testAgent()
			reviewer.STSIdentity = "reviewer"
			s.Config.Agents["reviewer"] = reviewer
			s.GitHubAuth = denyMinter{"reviewer"}
		}
		f.finishedRun()
		f.addRun("reviewer")
		f.addRun("removed")
		f.closeIssue()
		f.checkAfter(66*time.Minute, false)
		for _, r := range questionRequests(f.gh) {
			if r.Token != "tok-agents" {
				t.Errorf("read the issue with token %q, want tok-agents", r.Token)
			}
		}
	})
}

func TestSessionStaysOpenWithoutConfiguredAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.s.UpdateAgents(f.ctx, nil)
		f.closeIssue()
		f.checkAfter(3*time.Hour, true)
	})
}

func TestSessionClosedByPersonStaysClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.host.set(func() {
			delete(f.host.sessions, "session:1")
			delete(f.host.windows, "window:overview")
		})
		asked := len(questionRequests(f.gh))
		f.checkAfter(2*time.Hour, false)
		f.host.check(t, 1, 0)
		if got := len(questionRequests(f.gh)); got != asked {
			t.Errorf("%d requests about a group whose session is closed, want none", got-asked)
		}
		f.checkRunCount(1)

		f.run(f.ctx, f.s, qIssue)
		f.host.check(t, 2, 1)
		f.checkRunCount(2)
	})
}

func TestSessionStaysOpenWhenSavedRunCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.closeIssue()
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
		f := newCloserFixture(t, issueKey)
		f.finishedRun()
		f.closeIssue()
		f.host.set(func() { f.host.failKill = true })
		f.checkAfter(2*time.Hour, true)
		f.checkRunCount(1)
		f.host.set(func() { f.host.failKill = false })
		f.checkAfter(closeGroupsInterval, false)
		f.checkRunCount(0)
	})
}

func TestRunThatStartsWhileSessionClosesStaysListed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloserFixture(t, issueKey)
		f.setUp = func(s *Server) {
			closeGroup := s.CloseGroup
			s.CloseGroup = func(ctx context.Context, key string, idle func() bool) (bool, error) {
				closed, err := closeGroup(ctx, key, idle)
				f.run(f.ctx, s, qIssue)
				return closed, err
			}
		}
		f.finishedRun()
		f.closeIssue()
		f.checkAfter(66*time.Minute, false)
		f.host.check(t, 2, 1)
		checkGroupRun(t, groupRuns(t, f.s, issueKey), "running", "")
	})
}

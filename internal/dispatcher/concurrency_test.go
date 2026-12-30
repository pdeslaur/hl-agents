package dispatcher

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func concurrency(n int) func(*fleet.Agent) {
	return func(a *fleet.Agent) { a.Concurrency = n }
}

// anyItem is a source that finds work under every key.
type anyItem struct{}

func (anyItem) Next(context.Context, []string, reconcile.TokenFunc, reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	return nil, nil
}

func (anyItem) Resolver([]string, reconcile.TokenFunc) reconcile.Resolver { return anyItem{} }

func (anyItem) Resolve(_ context.Context, key string) (*reconcile.WorkItem, error) {
	repo, label, err := reconcile.ParseItemKey(key)
	return &reconcile.WorkItem{Repo: repo, Label: label, Issue: &reconcile.Issue{}}, err
}

func (f *queueFixture) findAnything() {
	f.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) { return anyItem{}, nil }
}

func (f *queueFixture) foundKeys(keys ...string) {
	f.t.Helper()
	var work []workqueue.WorkKey
	for _, key := range keys {
		work = append(work, workqueue.WorkKey{Agent: "worker", Source: "github", Key: key})
	}
	if err := f.queue.Add(work); err != nil {
		f.t.Fatal(err)
	}
}

// checkStartTimes is for work that can start in any order.
func (f *queueFixture) checkStartTimes(want ...string) {
	f.t.Helper()
	var got []string
	for _, start := range f.started() {
		_, after, _ := strings.Cut(start, " after ")
		got = append(got, after)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		f.t.Errorf("runs started: %q, want them after %q", f.started(), want)
	}
}

func TestReviewsGoOnAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			setReviews(a)
			a.Concurrency = 3
		})
		var keys []string
		for number := 11; number <= 15; number++ {
			pr := reviewablePR(fmt.Sprintf("%d-commit", number))
			pr.Number = number
			f.gh.AddIssue(pr)
			keys = append(keys, fmt.Sprintf("%s/pr-%d-%d-commit", qRepo, number, number))
		}
		f.foundKeys(keys...)
		f.runFor = 10 * time.Minute
		f.start()
		f.waitUntil(5 * time.Minute)
		f.checkStarts("pr-11-11-commit after 0s", "pr-12-12-commit after 0s", "pr-13-13-commit after 0s")
		f.waitUntil(time.Hour)
		f.checkStarts("pr-11-11-commit after 0s", "pr-12-12-commit after 0s", "pr-13-13-commit after 0s",
			"pr-14-14-commit after 10m0s", "pr-15-15-commit after 10m0s")
		f.checkQueued(0)
	})
}

func TestItemsThatClashWaitForEachOther(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*fleet.Agent)
		keys   []string
		want   []string
	}{
		"same label in two repositories": {
			keys: []string{qRepo + "/issue-1", "example/other/issue-1", qRepo + "/issue-2"},
			want: []string{"0s", "0s", "10m0s"},
		},
		"two commits of a pull request": {
			change: setReviews,
			keys:   []string{qRepo + "/pr-7-aaa", qRepo + "/pr-7-bbb", qRepo + "/pr-8-ccc"},
			want:   []string{"0s", "0s", "10m0s"},
		},
		"one commit in two pull requests": {
			change: setReviews,
			keys:   []string{qRepo + "/pr-7-aaa", qRepo + "/pr-8-aaa"},
			want:   []string{"0s", "10m0s"},
		},
		"pull requests with one number in two repositories": {
			change: setReviews,
			keys:   []string{qRepo + "/pr-7-aaa", "example/other/pr-7-bbb"},
			want:   []string{"0s", "0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, func(a *fleet.Agent) {
					if tt.change != nil {
						tt.change(a)
					}
					a.Prompt = "Work"
					a.Repos = append(a.Repos, "example/other")
					a.Concurrency = 3
				})
				f.findAnything()
				f.runFor = 10*time.Minute - time.Second
				f.foundKeys(tt.keys...)
				f.start()
				f.waitUntil(time.Hour)
				f.checkStartTimes(tt.want...)
			})
		})
	}
}

func TestRunsByHandCountTowardConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(2))
		f.runFor = 9*time.Minute + 30*time.Second
		if _, err := f.DispatchAsync(t.Context(), DispatchRequest{Agent: "worker", Label: "by-hand"}); err != nil {
			t.Fatal(err)
		}
		f.found(1, 2)
		f.start()
		f.waitUntil(time.Hour)
		f.checkStartTimes("0s", "0s", "10m0s")
	})
}

func TestQueueLeavesItemOfRunByHand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(3))
		f.runFor = 9*time.Minute + 30*time.Second
		if _, err := f.DispatchAsync(t.Context(), DispatchRequest{Agent: "worker", Label: "issue-1"}); err != nil {
			t.Fatal(err)
		}
		f.found(1, 2)
		f.start()
		f.waitUntil(time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-1 after 10m0s", "issue-2 after 0s")
	})
}

func TestSweepsStartOtherWorkUntilAgentIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(2))
		f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Fix it", Labels: []string{"agent"}})
		f.runFor = 10 * time.Minute
		var labels []string
		for range 3 {
			rec, err := f.Reconcile(t.Context(), "worker", true)
			if err != nil {
				t.Fatal(err)
			}
			if rec != nil {
				labels = append(labels, rec.Label)
			}
		}
		if got, want := strings.Join(labels, " "), "issue-1 issue-2"; got != want {
			t.Errorf("sweeps started %q, want %q", got, want)
		}
		f.waitUntil(time.Hour)
	})
}

func TestSweepSkipsItemOfAnotherRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(3))
		f.gh.AddIssue(githubtest.Issue{Number: 2, Title: "Not for agents"})
		f.runFor = 10 * time.Minute
		for i, want := range []bool{true, false} {
			rec, err := f.Reconcile(t.Context(), "worker", true)
			if err != nil || (rec != nil) != want {
				t.Errorf("sweep %d = %+v, %v, want a run: %t", i+1, rec, err, want)
			}
		}
		f.waitUntil(time.Hour)
	})
}

func TestRunsWithoutLabelInOneSecondGetTheirOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent := testAgent()
		agent.Prompt = "Work"
		agent.Concurrency = 2
		s := newTestServer(t, t.TempDir(), "worker", agent)
		s.Runner = runnerFunc(func(runner.RunRequest) (runner.RunResult, error) {
			time.Sleep(time.Minute)
			return runner.RunResult{}, nil
		})
		first, err := s.Reconcile(t.Context(), "worker", true)
		if err != nil || first == nil {
			t.Fatalf("Reconcile() = %+v, %v, want a run", first, err)
		}
		second, err := s.Reconcile(t.Context(), "worker", true)
		if err != nil || second == nil || second.Label == first.Label {
			t.Errorf("second Reconcile() = %+v, %v, want a run with another label than %s", second, err, first.Label)
		}
		time.Sleep(time.Hour)
	})
}

func TestRateLimitsHoldWhenRunsStartAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.Concurrency = 5
			a.RateLimits = []fleet.RateLimit{{Limit: 3, Per: "24h"}}
		})
		f.runFor = 10 * time.Minute
		for number := 3; number <= 5; number++ {
			f.gh.AddIssue(githubtest.Issue{Number: number, Title: "Fix it", Labels: []string{"agent"}})
		}
		f.found(1, 2, 3, 4, 5)
		f.start()
		f.waitUntil(23 * time.Hour)
		f.checkStartTimes("0s", "0s", "0s")
	})
}

func TestDailyAttemptsHoldWhenRunsStartAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.Concurrency = 3
			a.DailyAttempts = 1
		})
		f.runFor = 10 * time.Minute
		f.found(1, 2)
		f.start()
		// Another turn for both, while their runs go on.
		f.answered(1)
		f.answered(2)
		f.waitUntil(23 * time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-2 after 0s")
		f.checkQueued(2)
	})
}

func TestRaisedConcurrencyAppliesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.runFor = time.Hour
		f.found(1, 2)
		f.start()
		f.waitUntil(5 * time.Minute)
		f.checkStarts("issue-1 after 0s")
		f.agent.Concurrency = 2
		f.UpdateAgents(t.Context(), map[string]fleet.Agent{"worker": f.agent})
		f.waitUntil(6 * time.Minute)
		f.checkStarts("issue-1 after 0s", "issue-2 after 5m0s")
	})
}

func TestUpdateAgentsDuringQueueWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.Concurrency = 3
			a.RateLimits = []fleet.RateLimit{}
		})
		f.findAnything()
		f.start()
		const items = 50
		done := make(chan struct{})
		go func() {
			defer close(done)
			for n := range items {
				agent := f.agent
				agent.Concurrency = n % 4
				f.UpdateAgents(t.Context(), map[string]fleet.Agent{"worker": agent})
			}
		}()
		for number := range items {
			f.found(number + 1)
		}
		<-done
		f.waitUntil(time.Hour)
		if got := len(f.started()); got != items {
			t.Errorf("%d runs started, want %d", got, items)
		}
	})
}

func TestRunsThatFailTogetherPauseOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(2))
		f.runFor = time.Minute
		f.runErr = runner.ErrNotStarted
		f.found(1, 2)
		f.start()
		f.waitUntil(5 * time.Minute)
		if pause, ok := f.paused("worker"); !ok || pause.Failures != 1 {
			t.Errorf("pause = %+v, %t, want one after 1 failure", pause, ok)
		}
		f.set(func() { f.runErr = nil })
		f.waitUntil(time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-1 after 11m0s", "issue-2 after 0s", "issue-2 after 11m0s")
	})
}

func TestAnswerDoesNotWaitForUnrelatedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, concurrency(2))
		f.gh.AddIssue(githubtest.Issue{Number: qIssue, Title: "Add a flag", Labels: []string{"agent"}})
		q := githubissues.Question{Agent: "worker", Repo: qRepo, Issue: qIssue, Nonce: "n", Text: "Which flag?", CreatedAt: time.Now()}
		if _, err := f.Questions.Add(q); err != nil {
			t.Fatal(err)
		}
		f.runFor = 10 * time.Hour
		f.found(1)
		f.start()
		f.waitUntil(5 * time.Minute)
		if posts := questionPosts(f.gh); len(posts) != 1 {
			t.Fatalf("questions = %q, want one", posts)
		}
		comment(f.gh, "alice", "OWNER", "/answer --foo")
		f.waitUntil(8 * time.Minute)
		f.checkStarts("issue-1 after 0s", fmt.Sprintf("issue-%d after 6m0s", qIssue))
	})
}

func TestQueueLeavesItemOfPickedUpRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.change = concurrency(3)
		path := filepath.Join(f.dir, "workqueue.json")
		open := func() *workqueue.Queue {
			t.Helper()
			q, err := workqueue.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			return q
		}
		key := workqueue.WorkKey{Agent: "claude", Source: "github", Key: reconcile.ItemKey(qRepo, reconcile.IssueRunLabel(qIssue))}
		if err := open().Add([]workqueue.WorkKey{key}); err != nil {
			t.Fatal(err)
		}
		serve := func(s *Server, ctx context.Context) (ended chan struct{}) {
			ended = make(chan struct{})
			q := open()
			go func() {
				defer close(ended)
				s.RunQueue(ctx, q, 2*time.Minute)
			}()
			synctest.Wait()
			return ended
		}

		s, ctx, stop := f.start()
		ended := serve(s, ctx)
		if got := s.runs.count("claude"); got != 1 {
			t.Fatalf("%d runs before the restart, want 1", got)
		}
		stop()
		<-ended

		s, ctx, stop = f.start()
		ended = serve(s, ctx)
		defer func() {
			stop()
			<-ended
		}()
		time.Sleep(10 * time.Minute)
		if got := len(s.runs.list()); got != 1 {
			t.Errorf("%d runs after the restart, want only the picked-up one: %s", got, f.log.String())
		}
		if pause, ok := s.paused("claude"); ok {
			t.Errorf("agent paused: %+v", pause)
		}
		if rec, err := s.Reconcile(ctx, "claude", true); rec != nil || err != nil {
			t.Errorf("Reconcile() = %+v, %v, want nothing while the picked-up run goes on", rec, err)
		}
	})
}

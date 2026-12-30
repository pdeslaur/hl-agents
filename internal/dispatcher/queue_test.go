package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// queueFixture runs the agent worker on queued issues of a fake GitHub with issues 1 and 2.
type queueFixture struct {
	*Server
	t      *testing.T
	gh     *githubtest.GitHub
	queue  *workqueue.Queue
	path   string
	agent  fleet.Agent
	stop   func()
	began  time.Time
	runFor time.Duration
	// pollInterval is 2 minutes unless the test changes it.
	pollInterval time.Duration

	mu     sync.Mutex
	runErr error
	// starts has each run's label and when it started. checks counts the usage checks, which report googlePercent.
	starts        []string
	checks        int
	googlePercent int
}

// newQueueFixture's queue doesn't run yet. Call it in a synctest bubble, where midnight UTC is 24 hours away.
func newQueueFixture(t *testing.T, change func(*fleet.Agent)) *queueFixture {
	t.Helper()
	agent := questionAgent()
	if change != nil {
		change(&agent)
	}
	f := &queueFixture{t: t, gh: githubtest.New(t, qRepo, ""), agent: agent, began: time.Now(), pollInterval: 2 * time.Minute}
	for _, number := range []int{1, 2} {
		f.gh.AddIssue(githubtest.Issue{Number: number, Title: "Fix it", Labels: []string{"agent"}})
	}
	f.path = filepath.Join(t.TempDir(), "workqueue.json")
	f.open()
	return f
}

// open makes the server, as if hl-agentd started again when there was one.
func (f *queueFixture) open() {
	f.t.Helper()
	f.Server = newQuestionServer(f.t, filepath.Dir(f.path), f.agent, f.gh, runnerFunc(f.run))
	var err error
	if f.queue, err = workqueue.Open(f.path); err != nil {
		f.t.Fatal(err)
	}
}

// watch has the server poll GitHub.
func (f *queueFixture) watch() {
	f.Config.Sources = &fleet.Sources{GitHub: &fleet.GitHubSource{ObserverIdentity: "reader"}}
}

func (f *queueFixture) run(req runner.RunRequest) (runner.RunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(req.Command) > 0 && req.Command[0] == "sh" {
		f.checks++
		m, _ := mountAt(req, usage.GuestDir)
		report := fmt.Sprintf(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]}]}}}`,
			1-float64(f.googlePercent)/100, time.Now().Add(7*24*time.Hour).UTC().Format(time.RFC3339))
		return runner.RunResult{}, os.WriteFile(filepath.Join(m.HostPath, "usage.json"), []byte(report), 0o600)
	}
	f.starts = append(f.starts, fmt.Sprintf("%s after %s", req.Label, time.Since(f.began)))
	err := f.runErr
	f.mu.Unlock()
	time.Sleep(f.runFor)
	f.mu.Lock()
	return runner.RunResult{SessionID: "s"}, err
}

// set changes the fixture while its queue runs.
func (f *queueFixture) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// started returns the runs that started, sorted by label.
func (f *queueFixture) started() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(slices.Values(f.starts))
}

func (f *queueFixture) start() {
	ctx, cancel := context.WithCancel(f.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.RunQueue(ctx, f.queue, f.pollInterval)
	}()
	f.stop = func() {
		cancel()
		<-done
	}
	f.t.Cleanup(f.stop)
	synctest.Wait()
}

func queuedIssue(number int) workqueue.WorkKey {
	return workqueue.WorkKey{Agent: "worker", Source: "github", Key: fmt.Sprintf("%s/issue-%d", qRepo, number)}
}

// found queues issues as a poll does.
func (f *queueFixture) found(numbers ...int) {
	f.t.Helper()
	var keys []workqueue.WorkKey
	for _, number := range numbers {
		keys = append(keys, queuedIssue(number))
	}
	if err := f.queue.Add(keys); err != nil {
		f.t.Fatal(err)
	}
}

// answered queues an issue whose question was just answered.
func (f *queueFixture) answered(number int) {
	f.t.Helper()
	if err := f.queue.Enqueue(queuedIssue(number), urgent); err != nil {
		f.t.Fatal(err)
	}
}

// waitUntil waits until d after the fixture was made.
func (f *queueFixture) waitUntil(d time.Duration) {
	time.Sleep(time.Until(f.began.Add(d)))
	synctest.Wait()
}

func (f *queueFixture) checkStarts(want ...string) {
	f.t.Helper()
	if got := f.started(); !slices.Equal(got, want) {
		f.t.Errorf("runs started: %q, want %q", got, want)
	}
}

func (f *queueFixture) checkOrder(want ...string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.starts[:min(len(f.starts), len(want))]; !slices.Equal(got, want) {
		f.t.Errorf("runs started: %q, want first %q", f.starts, want)
	}
}

func (f *queueFixture) checkRequests(want int) {
	f.t.Helper()
	if got := f.gh.Requests(); len(got) != want {
		f.t.Errorf("%d GitHub requests after %s, want %d: %+v", len(got), time.Since(f.began), want, got)
	}
}

func (f *queueFixture) checkQueued(want int) {
	f.t.Helper()
	raw, err := os.ReadFile(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	var queued []any
	if err := json.Unmarshal(raw, &queued); err != nil {
		f.t.Fatal(err)
	}
	if len(queued) != want {
		f.t.Errorf("queue after %s = %s, want %d items", time.Since(f.began), raw, want)
	}
}

func TestQueuedWorkWaitsWithoutRequests(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(*queueFixture)
		want  time.Duration
	}{
		{"paused", func(f *queueFixture) { f.pauses.fail("worker", 0, "no token", time.Now()) }, 10 * time.Minute},
		{"rateLimits", func(f *queueFixture) { countRuns(f.t, f.Server, "worker", 10) }, 24 * time.Hour},
		{"running", func(f *queueFixture) {
			rec := &RunRecord{Agent: "worker"}
			f.runs.start(rec)
			time.AfterFunc(90*time.Second, func() { f.runs.end(rec) })
		}, 2 * time.Minute},
		{"interrupted run", func(f *queueFixture) {
			container := transcript.ContainerName("worker", transcript.NewRun("", "worker", "issue-1", time.Now()))
			f.hold(container)
			time.AfterFunc(90*time.Second, func() {
				f.Server.mu.Lock()
				defer f.Server.mu.Unlock()
				delete(f.heldRuns, container)
			})
		}, 2 * time.Minute},
		{"nothing", func(*queueFixture) {}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, nil)
				tt.setup(f)
				f.answered(1)
				f.start()
				if tt.want > 0 {
					f.waitUntil(tt.want - time.Second)
					f.checkRequests(0)
					f.checkStarts()
				}
				f.waitUntil(tt.want + 12*time.Hour)
				f.checkStarts(fmt.Sprintf("issue-1 after %s", tt.want))
				f.checkQueued(0)
			})
		})
	}
}

func TestQueuedWorkStartsRightAfterPreviousRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.runFor = 10 * time.Minute
		f.found(1, 2)
		f.start()

		f.waitUntil(5 * time.Minute)
		f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Answered", Labels: []string{"agent"}})
		f.answered(3)
		f.waitUntil(5 * time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-2 after 20m0s", "issue-3 after 10m0s")
	})
}

func TestLookupsUseTokenOfAgent(t *testing.T) {
	for name, lookUp := range map[string]func(*queueFixture){
		"queue": func(f *queueFixture) {
			f.found(1)
			f.start()
		},
		"reconcile": func(f *queueFixture) { reconcileOnce(f.t, f.Server) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, nil)
				lookUp(f)
				reqs := f.gh.Requests()
				if len(reqs) == 0 {
					t.Fatal("no GitHub requests, want a lookup")
				}
				for _, r := range reqs {
					if want := "tok-runner-for-worker"; r.Token != want {
						t.Errorf("%s has token %q, want %q", r.Path, r.Token, want)
					}
				}
			})
		})
	}
}

func TestQueuedWorkStartsRightAwayWhenAgentIsIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.start()
		f.waitUntil(90 * time.Minute)
		f.found(1)
		f.waitUntil(2 * time.Hour)
		f.checkStarts("issue-1 after 1h30m0s")
	})
}

func TestAuditsArePacedByRateLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.QuestionIdentity = ""
			a.RateLimits = []fleet.RateLimit{{Limit: 1, Per: "6h"}}
			a.Reconciler = &fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}}}
			a.Prompt = "Audit {{.Data.Path}}"
		})
		f.gh.Push("commit-1",
			githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"},
			githubtest.TreeEntry{Path: "internal/b", Type: "tree", SHA: "sha-b"},
		)
		f.watch()
		f.start()
		f.waitUntil(24 * time.Hour)
		f.checkStarts(githubpaths.RunLabel("internal/a")+" after 0s", githubpaths.RunLabel("internal/b")+" after 6h0m0s")
	})
}

func TestUsageLimitIsCheckedOnceForAllItems(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.QuestionIdentity = ""
			a.CLIs = []fleet.CLI{{Image: "ghcr.io/example/agy", CLI: "agy", Model: "gemini-3-pro", Command: []string{"agy", "-p"},
				UsageLimit: &fleet.UsageLimit{Plan: usage.PlanGoogle, MaxPercent: 60}}}
		})
		f.googlePercent = 90
		f.answered(1)
		f.found(2)
		f.start()
		lookup := len(f.gh.Requests())
		if lookup == 0 {
			t.Error("no GitHub requests, want a lookup before the usage check")
		}

		f.waitUntil(10*time.Minute - time.Second)
		f.checkRequests(lookup)
		f.checkStarts()
		f.set(func() {
			if f.checks != 1 {
				t.Errorf("%d usage checks, want 1", f.checks)
			}
			f.googlePercent = 10
		})
		f.waitUntil(11 * time.Minute)
		f.checkStarts("issue-1 after 10m0s", "issue-2 after 10m0s")
	})
}

func TestItemWithoutWorkIsDroppedAndNotLookedUpInALoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Not for agents"})
		f.found(3)
		f.start()
		f.checkQueued(0)
		lookup := len(f.gh.Requests())
		if lookup == 0 {
			t.Error("no GitHub requests, want a lookup")
		}

		for at := 5 * time.Second; at < 30*time.Second; at += 5 * time.Second {
			f.waitUntil(at)
			f.found(3)
		}
		f.checkRequests(lookup)
		f.waitUntil(30 * time.Second)
		f.checkRequests(2 * lookup)
		f.checkStarts()
		f.checkQueued(0)
	})
}

func TestPullRequestWithPendingCIIsLookedUpOncePerPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) {
			a.QuestionIdentity = ""
			a.Reconciler = &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}}
			a.Prompt = "Fix #{{.PR.Number}}"
		})
		pr := githubtest.Issue{
			Number:         7,
			Title:          "Add a cache",
			IsPullRequest:  true,
			Branch:         "agent/issue-7",
			HeadSHA:        "commit-1",
			Mergeable:      new(true),
			MergeableState: "unstable",
			Commits:        []githubtest.Commit{{Parents: 1}},
			CheckRuns:      []githubtest.CheckRun{{Name: "test", Status: "in_progress"}},
		}
		f.gh.AddIssue(pr)
		f.watch()
		f.start()
		f.waitUntil(9 * time.Minute)
		lookups := 0
		for _, r := range f.gh.Requests() {
			if r.Path == "/repos/"+qRepo+"/pulls/7" {
				lookups++
			}
		}
		if lookups != 5 {
			t.Errorf("looked up the pull request %d times in 5 polls, want 5", lookups)
		}
		f.checkStarts()

		pr.CheckRuns = []githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure"}}
		f.gh.AddIssue(pr)
		f.waitUntil(11 * time.Minute)
		f.checkStarts("pr-7 after 10m0s")
	})
}

func TestQueuedWorkIsDroppedWithoutLookup(t *testing.T) {
	changed := func(change func(*fleet.Agent)) map[string]fleet.Agent {
		agent := questionAgent()
		change(&agent)
		return map[string]fleet.Agent{"worker": agent}
	}
	for name, agents := range map[string]map[string]fleet.Agent{
		"agent removed":         {},
		"no reconciler":         changed(func(a *fleet.Agent) { a.Reconciler = nil }),
		"other reconciler kind": changed(func(a *fleet.Agent) { a.Reconciler = &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{}} }),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, nil)
				f.pauses.fail("worker", 0, "no token", time.Now())
				f.found(1, 2)
				f.start()
				f.checkQueued(2)
				f.UpdateAgents(t.Context(), agents)
				f.waitUntil(time.Hour)
				f.checkQueued(0)
				f.checkRequests(0)
				f.checkStarts()
			})
		})
	}
}

func TestQueuedWorkIsKeptWhenGitHubFails(t *testing.T) {
	for name, queue := range map[string]func(*queueFixture){
		"found":    func(f *queueFixture) { f.found(1) },
		"answered": func(f *queueFixture) { f.answered(1) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, nil)
				f.gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: qIssuesPath + "1", Times: 1})
				queue(f)
				f.start()
				f.waitUntil(5 * time.Hour)
				f.checkStarts("issue-1 after 10m0s")
			})
		})
	}
}

func TestQueuedWorkThatCannotBePreparedIsNotRetriedInALoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) { a.Prompt = "{{.PR.Number}}" })
		f.found(1)
		f.start()
		lookup := len(f.gh.Requests())
		f.waitUntil(10*time.Minute - time.Second)
		f.checkRequests(lookup)
		f.waitUntil(10 * time.Minute)
		f.checkRequests(2 * lookup)
		f.checkStarts()
		f.checkQueued(1)
	})
}

func TestAnswerKeepsItsTurnWhenRunNeverStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.runErr = runner.ErrNotStarted
		f.answered(1)
		f.start()
		f.set(func() { f.runErr = nil })
		f.waitUntil(5 * time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-1 after 10m0s")
	})
}

func TestQueuedWorkStartsWhenRateLimitSlotOpens(t *testing.T) {
	for name, tt := range map[string]struct {
		limits  []fleet.RateLimit
		restart bool
		want    []string
	}{
		"one window": {
			limits: []fleet.RateLimit{{Limit: 1, Per: "90m"}},
			want:   []string{"issue-1 after 0s", "issue-2 after 1h30m0s", "issue-3 after 3h0m0s"},
		},
		"the window that opens last": {
			limits: []fleet.RateLimit{{Limit: 1, Per: "1h"}, {Limit: 2, Per: "5h"}},
			want:   []string{"issue-1 after 0s", "issue-2 after 1h0m0s", "issue-3 after 5h0m0s"},
		},
		"after a restart": {
			limits:  []fleet.RateLimit{{Limit: 1, Per: "90m"}},
			restart: true,
			want:    []string{"issue-1 after 0s", "issue-2 after 1h30m0s", "issue-3 after 3h0m0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, func(a *fleet.Agent) { a.RateLimits = tt.limits })
				f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Fix it", Labels: []string{"agent"}})
				f.found(1, 2, 3)
				f.start()
				if tt.restart {
					f.waitUntil(30 * time.Minute)
					f.stop()
					f.open()
					f.start()
				}
				f.waitUntil(12 * time.Hour)
				f.checkStarts(tt.want...)
			})
		})
	}
}

func TestQueuedWorkWaitsForNextDayWithoutAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) { a.DailyAttempts = 1 })
		f.answered(1)
		f.start()
		f.found(1)
		f.waitUntil(30 * time.Hour)
		f.checkStarts("issue-1 after 0s", "issue-1 after 24h0m0s")
	})
}

func TestAnswerGivesQueuedWorkNewAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) { a.DailyAttempts = 1 })
		f.gh.AddIssue(githubtest.Issue{Number: qIssue, Title: "Add a flag", Labels: []string{"agent"}})
		r := &askRunner{ask: "Which flag?"}
		f.Runner = r
		f.answered(qIssue)
		f.start()
		if posts := questionPosts(f.gh); len(r.runs()) != 1 || len(posts) != 1 {
			t.Fatalf("%d runs and questions %q, want one each", len(r.runs()), posts)
		}

		f.waitUntil(time.Minute)
		r.ask = ""
		comment(f.gh, "alice", "OWNER", "/answer 1")
		f.answered(qIssue)
		f.waitUntil(2 * time.Minute)
		if got := len(r.runs()); got != 2 {
			t.Errorf("%d runs after the answer, want 2", got)
		}
		if posts := questionPosts(f.gh); len(posts) != 1 {
			t.Errorf("questions = %q, want one", posts)
		}
	})
}

// slowResolver takes a minute to look up its item. It counts calls to Next.
type slowResolver struct {
	item  reconcile.WorkItem
	nexts int
}

func (r *slowResolver) Next(context.Context, []string, reconcile.TokenFunc, reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	r.nexts++
	return &r.item, nil
}

func (r *slowResolver) Resolver([]string, reconcile.TokenFunc) reconcile.Resolver { return r }

func (r *slowResolver) Resolve(context.Context, string) (*reconcile.WorkItem, error) {
	time.Sleep(time.Minute)
	return &r.item, nil
}

func TestReconcileWaitsForLookupOfQueuedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.runFor = 10 * time.Minute
		src := &slowResolver{item: reconcile.WorkItem{Repo: qRepo, Label: "issue-1", Issue: &reconcile.Issue{Number: 1}}}
		f.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) { return src, nil }
		f.answered(1)
		f.start()

		rec, err := f.Reconcile(t.Context(), "worker", false)
		if rec != nil || err != nil {
			t.Errorf("Reconcile() = %+v, %v, want nothing while the queued work runs", rec, err)
		}
		if src.nexts != 0 {
			t.Errorf("looked for other work %d times, want 0", src.nexts)
		}
		f.waitUntil(time.Hour)
		f.checkStarts("issue-1 after 1m0s")
	})
}

package dispatcher

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// lists counts the requests for lists of open issues in gh's repository.
func lists(gh *githubtest.GitHub, repo string) (n int) {
	for _, r := range gh.Requests() {
		if r.Path == "/repos/"+repo+"/issues" {
			n++
		}
	}
	return n
}

func TestAgentsShareOnePoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Questions mount a file that tests don't have.
		f := newQueueFixture(t, func(a *fleet.Agent) { a.QuestionIdentity = "" })
		f.watch()
		f.Config.Agents["other"] = f.agent
		for _, agent := range []string{"worker", "other"} {
			f.pauses.fail(agent, "no token", time.Now())
		}
		f.Runner = runnerFunc(func(req runner.RunRequest) (runner.RunResult, error) {
			checkNoToken(t, req, "tok-reader")
			return f.run(req)
		})
		f.start()
		f.checkRequests(2)
		for _, r := range f.gh.Requests() {
			if r.Token != "tok-reader" {
				t.Errorf("%s has token %q, want that of the observerIdentity", r.Path, r.Token)
			}
		}
		f.checkQueued(4)

		f.waitUntil(10*time.Minute - time.Second)
		if got, want := lists(f.gh, qRepo), 5; got != want {
			t.Errorf("%d lists of issues in 10 minutes, want %d, one per pollInterval", got, want)
		}
		f.waitUntil(10 * time.Minute)
		f.checkStarts("issue-1 after 10m0s", "issue-1 after 10m0s", "issue-2 after 10m0s", "issue-2 after 10m0s")
	})
}

// openQuestion adds issue 3 with an open question of the agent, and returns the function that answers it.
func (f *queueFixture) openQuestion() (answer func()) {
	f.t.Helper()
	f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Unclear", Labels: []string{"agent"}})
	f.gh.AddComment(3, githubtest.Comment{Author: githubtest.BotLogin, Body: "Which flag?", CreatedAt: time.Now()})
	if err := f.Questions.Update(githubissues.Question{Agent: "worker", Repo: qRepo, Issue: 3, CommentID: f.gh.Comments(3)[0].ID, PostedAt: time.Now()}); err != nil {
		f.t.Fatal(err)
	}
	return func() {
		f.gh.AddComment(3, githubtest.Comment{Author: "alice", AuthorType: "User", AuthorAssociation: "OWNER", Body: "/answer --foo", CreatedAt: time.Now()})
	}
}

func TestAnsweredIssueGoesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.watch()
		f.pauses.fail("worker", "no token", time.Now())
		answer := f.openQuestion()
		f.start()
		f.waitUntil(5 * time.Minute)
		answer()
		f.waitUntil(10 * time.Minute)
		f.checkOrder("issue-3 after 10m0s", "issue-1 after 10m0s")
	})
}

func TestAnsweredIssueGoesFirstWhenAgentIsBusyAtEachPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.watch()
		// Runs end at 1m30s and 3m, while polls are at even minutes.
		f.runFor = 90 * time.Second
		answer := f.openQuestion()
		f.start()
		f.waitUntil(time.Minute)
		answer()
		f.waitUntil(5 * time.Minute)
		f.checkOrder("issue-1 after 0s", "issue-2 after 1m30s", "issue-3 after 3m0s")
	})
}

func TestAnswerIsReadBetweenSlowPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.pollInterval = 30 * time.Minute
		answer := f.openQuestion()
		f.start()
		f.waitUntil(5 * time.Minute)
		f.checkStarts()
		answer()
		f.waitUntil(7 * time.Minute)
		f.checkStarts("issue-3 after 6m0s")
	})
}

func TestPullRequestThatWasNotReadyIsLookedUpBetweenSlowPolls(t *testing.T) {
	unknown := func(pr *githubtest.Issue) { pr.Mergeable, pr.MergeableState = nil, "unknown" }
	setPRs := func(a *fleet.Agent) {
		a.QuestionIdentity = ""
		a.Reconciler = &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}}
		a.Prompt = "Fix #{{.PR.Number}}"
	}
	for name, tt := range map[string]struct {
		agent  func(*fleet.Agent)
		checks []githubtest.CheckRun
		change func(*githubtest.Issue)
		// known is whether GitHub finishes its check for conflicts after 3 minutes.
		known bool
		want  string
	}{
		"fix, unknown mergeability":    {setPRs, []githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure"}}, unknown, true, "pr-7 after 4m0s"},
		"review, unknown mergeability": {setReviews, nil, unknown, true, "pr-7-commit-1 after 4m0s"},
		"review, fresh pull request": {setReviews, nil, func(pr *githubtest.Issue) { pr.UpdatedAt = time.Now() }, false,
			"pr-7-commit-1 after 2m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, tt.agent)
				f.pollInterval = 30 * time.Minute
				f.watch()
				pr := reviewablePR("commit-1")
				pr.Commits, pr.CheckRuns = []githubtest.Commit{{Parents: 1}}, tt.checks
				ready := pr
				tt.change(&pr)
				f.gh.AddIssue(pr)
				f.start()
				f.checkStarts()
				f.checkQueued(1)
				if tt.known {
					f.waitUntil(3 * time.Minute)
					f.checkStarts()
					f.gh.AddIssue(ready)
				}
				f.waitUntil(5 * time.Minute)
				f.checkStarts(tt.want)
			})
		})
	}
}

func TestQueuedWorkStartsAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) { a.RateLimits = []fleet.RateLimit{{Limit: 1, Per: "1h"}} })
		f.watch()
		f.start()
		f.waitUntil(30 * time.Minute)
		f.stop()

		// Only the saved queue knows of the work.
		f.gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/" + qRepo + "/issues", Times: 1000})
		f.open()
		f.watch()
		f.start()
		f.waitUntil(90 * time.Minute)
		f.checkStarts("issue-1 after 0s", "issue-2 after 1h0m0s")
	})
}

func TestQueuedWorkStopsWaitingWhenReasonIsGone(t *testing.T) {
	for name, tt := range map[string]struct {
		block func(*queueFixture)
		end   func(*queueFixture)
		want  string
	}{
		"restart ends a pause": {
			block: func(f *queueFixture) { f.pauses.fail("worker", "no token", time.Now()) },
			end: func(f *queueFixture) {
				f.stop()
				f.open()
				f.start()
			},
			want: "issue-1 after 1m0s",
		},
		"run by hand ends a pause": {
			block: func(f *queueFixture) { f.pauses.fail("worker", "no token", time.Now()) },
			end: func(f *queueFixture) {
				if _, err := f.Dispatch(f.t.Context(), DispatchRequest{Agent: "worker", Label: "by-hand"}); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "issue-1 after 2m0s",
		},
		"rate limit is raised": {
			block: func(f *queueFixture) {
				countRuns(f.t, f.Server, "worker", f.agent.RateLimits[0].Limit)
			},
			end: func(f *queueFixture) {
				raised := f.agent
				raised.RateLimits = []fleet.RateLimit{{Limit: 11, Per: "24h"}}
				f.UpdateAgents(f.t.Context(), map[string]fleet.Agent{"worker": raised})
			},
			want: "issue-1 after 1m0s",
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newQueueFixture(t, nil)
				tt.block(f)
				f.answered(1)
				f.start()
				f.waitUntil(time.Minute)
				f.checkStarts()
				tt.end(f)
				f.waitUntil(3 * time.Minute)
				if got := strings.Join(f.started(), ", "); !strings.Contains(got, tt.want) {
					t.Errorf("runs started: %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestReloadChangesPolledRepositoriesDuringRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const added = "example/added"
		f := newQueueFixture(t, nil)
		f.watch()
		f.runFor = 30 * time.Minute
		other := githubtest.New(t, added, "")
		other.AddIssue(githubtest.Issue{Number: 7, Title: "Fix it", Labels: []string{"agent"}})
		mux := http.NewServeMux()
		mux.Handle("/repos/"+added+"/", other)
		mux.Handle("/", f.gh)
		f.GitHub = &github.Client{HTTPClient: &http.Client{Transport: githubtest.Transport(mux)}}
		f.start()
		f.waitUntil(time.Minute)

		changed := f.agent
		changed.Repos = []string{added}
		f.UpdateAgents(t.Context(), map[string]fleet.Agent{"worker": changed})
		polled := lists(f.gh, qRepo)
		f.waitUntil(45 * time.Minute)

		// Issue 2 was queued, but its repository is gone.
		f.checkStarts("issue-1 after 0s", "issue-7 after 30m0s")
		if got := lists(f.gh, qRepo); got != polled {
			t.Errorf("polled the removed repository %d times, want 0", got-polled)
		}
		if runs := f.runs.list(); runs[len(runs)-1].Status != "succeeded" {
			t.Errorf("run during the reload = %+v, want it to succeed", runs[len(runs)-1])
		}
	})
}

func TestScheduleWithoutReconcilerStillRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, func(a *fleet.Agent) { a.DailyAttempts = 1 })
		f.watch()
		alone := testAgent()
		alone.Schedule = "20m"
		f.Config.Agents["alone"] = alone
		f.start()
		f.StartScheduler(t.Context())
		f.waitUntil(time.Hour + time.Minute)

		started := map[string][]time.Duration{}
		for _, run := range slices.Backward(f.runs.list()) {
			started[run.Agent] = append(started[run.Agent], run.StartedAt.Sub(f.began))
		}
		want := map[string][]time.Duration{"alone": {20 * time.Minute, 40 * time.Minute, time.Hour}, "worker": {0, 0}}
		if !maps.EqualFunc(started, want, slices.Equal) {
			t.Errorf("runs by agent started after %v, want %v", started, want)
		}
	})
}

func TestReconcilerWithoutObserverIdentityIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.start()
		var log bytes.Buffer
		ctx := clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&log, nil)))
		f.UpdateAgents(ctx, map[string]fleet.Agent{"deployed": f.agent, "alone": testAgent()})
		f.waitUntil(2 * time.Hour)
		f.checkRequests(0)
		if got := log.String(); strings.Count(got, "level=ERROR") != 1 || !strings.Contains(got, "observerIdentity\" agent=deployed") {
			t.Errorf("log = %s, want one error about observerIdentity that names the agent", got)
		}
	})
}

func TestQueuedReviews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, setReviews)
		f.watch()
		pr := reviewablePR("commit-1")
		pr.Labels = []string{"skip-review"}
		f.gh.AddIssue(pr)
		f.start()
		f.waitUntil(time.Hour + time.Minute)
		f.checkStarts()
		if check := onlyCheck(t, f.gh); check.Conclusion != "skipped" {
			t.Errorf("check of an excluded pull request = %+v, want skipped", check)
		}

		pr = f.gh.Issue(7)
		pr.Labels = nil
		f.gh.AddIssue(pr)
		f.waitUntil(time.Hour + 3*time.Minute)
		f.checkStarts(fmt.Sprintf("pr-7-commit-1 after %s", time.Hour+2*time.Minute))
	})
}

package dispatcher

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func newEvent(eventType, repo, data string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(data))
	r.Header.Set("ce-specversion", "1.0")
	r.Header.Set("ce-id", "delivery-1")
	r.Header.Set("ce-source", "https://github.com")
	r.Header.Set("ce-type", eventType)
	r.Header.Set("ce-subject", repo)
	return r
}

func checkStatus(t *testing.T, s *Server, r *http.Request, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	s.EventHandler().ServeHTTP(w, r)
	if w.Code != want {
		t.Errorf("%s %s = %d %s, want %d", r.Method, r.URL.Path, w.Code, w.Body, want)
	}
}

// send reports a change of an item, and waits until it's handled.
func (f *queueFixture) send(eventType string, number int) {
	f.t.Helper()
	f.sendData(eventType, fmt.Sprintf(`{"action":"edited","number":%d}`, number))
}

func (f *queueFixture) sendData(eventType, data string) {
	f.t.Helper()
	checkStatus(f.t, f.Server, newEvent(eventType, qRepo, data), http.StatusAccepted)
	synctest.Wait()
}

// newEventFixture's repository starts without work, and is polled at the start and then once per day.
func newEventFixture(t *testing.T, change func(*fleet.Agent)) *queueFixture {
	t.Helper()
	f := newQueueFixture(t, change)
	for _, number := range []int{1, 2} {
		f.gh.AddIssue(githubtest.Issue{Number: number, Title: "Not for agents"})
	}
	f.pollInterval = 24 * time.Hour
	f.watch()
	return f
}

func (f *queueFixture) addWork(number int) {
	f.gh.AddIssue(githubtest.Issue{Number: number, Title: "Fix it", Labels: []string{"agent"}})
}

func (f *queueFixture) reads(path string) (n int) {
	for _, r := range f.gh.Requests() {
		if r.Path == path && r.Token == "tok-reader" {
			n++
		}
	}
	return n
}

func TestEventStatus(t *testing.T) {
	const issue = `{"action":"opened","number":1}`
	without := func(header string) *http.Request {
		r := newEvent("github.issues", qRepo, issue)
		r.Header.Del(header)
		return r
	}
	oldVersion := newEvent("github.issues", qRepo, issue)
	oldVersion.Header.Set("ce-specversion", "0.3")
	padded := func(size int) string { return issue + strings.Repeat(" ", size-len(issue)) }

	for name, tt := range map[string]struct {
		req  *http.Request
		want int
	}{
		"issue":              {newEvent("github.issues", qRepo, issue), http.StatusAccepted},
		"64 KiB":             {newEvent("github.issues", qRepo, padded(64<<10)), http.StatusAccepted},
		"over 64 KiB":        {newEvent("github.issues", qRepo, padded(64<<10+1)), http.StatusRequestEntityTooLarge},
		"unknown type":       {newEvent("github.star", "", "not JSON"), http.StatusAccepted},
		"no version":         {without("ce-specversion"), http.StatusBadRequest},
		"other version":      {oldVersion, http.StatusBadRequest},
		"no ID":              {without("ce-id"), http.StatusBadRequest},
		"no source":          {without("ce-source"), http.StatusBadRequest},
		"no type":            {without("ce-type"), http.StatusBadRequest},
		"no subject":         {without("ce-subject"), http.StatusBadRequest},
		"subject with path":  {newEvent("github.issues", qRepo+"/issues", issue), http.StatusBadRequest},
		"data isn't JSON":    {newEvent("github.issues", qRepo, "number=1"), http.StatusBadRequest},
		"no number":          {newEvent("github.issues", qRepo, `{"action":"opened"}`), http.StatusBadRequest},
		"negative number":    {newEvent("github.issues", qRepo, `{"number":-1}`), http.StatusBadRequest},
		"number is a string": {newEvent("github.issues", qRepo, `{"number":"1"}`), http.StatusBadRequest},
		"comment":            {newEvent("github.issue_comment", qRepo, `{"action":"created","number":1}`), http.StatusAccepted},
		"comment, no number": {newEvent("github.issue_comment", qRepo, `{"action":"created"}`), http.StatusBadRequest},
		"check":              {newEvent("github.check_run", qRepo, `{"action":"completed","sha":"commit-1","numbers":[]}`), http.StatusAccepted},
		"check, no sha":      {newEvent("github.check_suite", qRepo, `{"action":"completed","numbers":[1]}`), http.StatusBadRequest},
		"check, long sha":    {newEvent("github.check_run", qRepo, `{"action":"completed","sha":"`+strings.Repeat("a", 513)+`"}`), http.StatusBadRequest},
		"push":               {newEvent("github.push", qRepo, `{"ref":"refs/heads/main","sha":"commit-1"}`), http.StatusAccepted},
		"push of a tag":      {newEvent("github.push", qRepo, `{"ref":"refs/tags/v1","sha":"commit-1"}`), http.StatusAccepted},
		"push, no ref":       {newEvent("github.push", qRepo, `{"sha":"commit-1"}`), http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, nil)
				f.start()
				checkStatus(t, f.Server, tt.req, tt.want)
			})
		})
	}
}

func TestEventIsRefusedWhenNothingReadsGitHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		event := func() *http.Request { return newEvent("github.issues", qRepo, `{"number":1}`) }
		checkStatus(t, f.Server, event(), http.StatusServiceUnavailable)
		f.start()
		checkStatus(t, f.Server, event(), http.StatusServiceUnavailable)
	})
}

func TestEventSocketOnlyTakesEvents(t *testing.T) {
	s := &Server{}
	for _, route := range []string{"POST /runs", "POST /interactive", "POST /reconcile", "GET /agents", "GET /runs", "GET /groups/key", "GET /healthz", "GET /"} {
		method, path, _ := strings.Cut(route, " ")
		checkStatus(t, s, httptest.NewRequest(method, path, strings.NewReader("{}")), http.StatusNotFound)
	}
	checkStatus(t, s, httptest.NewRequest(http.MethodGet, "/events", nil), http.StatusMethodNotAllowed)
}

func TestControlSocketTakesNoEvents(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).Handler(t.Context()).ServeHTTP(w, newEvent("github.issues", qRepo, `{"number":1}`))
	if w.Code != http.StatusNotFound {
		t.Errorf("POST /events on the control socket = %d, want 404", w.Code)
	}
}

func setPRs(a *fleet.Agent) {
	a.QuestionIdentity = ""
	a.Reconciler = &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}}
	a.Prompt = "Fix #{{.PR.Number}}"
}

func failingPR() githubtest.Issue {
	pr := reviewablePR("commit-1")
	pr.Commits = []githubtest.Commit{{Parents: 1}}
	pr.CheckRuns = []githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure"}}
	return pr
}

func TestEventStartsWorkBetweenPolls(t *testing.T) {
	failing := failingPR()
	conflicted := failingPR()
	conflicted.CheckRuns, conflicted.Mergeable, conflicted.MergeableState = nil, new(false), "dirty"
	passed := reviewablePR("commit-1")
	passed.CheckRuns = []githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "success"}}
	const (
		checked = `{"action":"completed","sha":"commit-1","numbers":[]}`
		pushed  = `{"ref":"refs/heads/main","sha":"commit-2"}`
	)
	for name, tt := range map[string]struct {
		agent     func(*fleet.Agent)
		item      githubtest.Issue
		eventType string
		data      string
		want      string
	}{
		"issue": {nil, githubtest.Issue{Number: 3, Title: "New", Labels: []string{"agent"}}, "github.issues",
			`{"action":"opened","number":3}`, "issue-3 after 1h0m0s"},
		"pull request":    {setPRs, failing, "github.pull_request", `{"number":7}`, "pr-7 after 1h0m0s"},
		"review":          {setPRs, failing, "github.pull_request_review", `{"number":7}`, "pr-7 after 1h0m0s"},
		"comment":         {setPRs, failing, "github.issue_comment", `{"action":"created","number":7}`, "pr-7 after 1h0m0s"},
		"commit to check": {setReviews, reviewablePR("commit-1"), "github.pull_request", `{"number":7}`, "pr-7-commit-1 after 1h0m0s"},
		"failed check":    {setPRs, failing, "github.check_run", checked, "pr-7 after 1h0m0s"},
		"failed suite":    {setPRs, failing, "github.check_suite", checked, "pr-7 after 1h0m0s"},
		"passed suite":    {setReviews, passed, "github.check_suite", checked, "pr-7-commit-1 after 1h0m0s"},
		"push, conflict":  {setPRs, conflicted, "github.push", pushed, "pr-7 after 1h0m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, tt.agent)
				f.start()
				f.waitUntil(time.Hour)
				f.gh.AddIssue(tt.item)
				f.sendData(tt.eventType, tt.data)
				f.checkStarts(tt.want)
			})
		})
	}
}

func TestBurstOfEventsStartsOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		// Keeps the item in the queue.
		f.pauses.fail("worker", 0, "no token", time.Now())
		f.start()
		f.waitUntil(time.Minute)
		f.addWork(3)
		for range 100 {
			f.send("github.issues", 3)
		}
		f.checkQueued(1)
		if got := f.reads(qIssuesPath + "3"); got != 1 {
			t.Errorf("read the issue %d times during the burst, want 1", got)
		}
		f.waitUntil(5 * time.Minute)
		f.checkQueued(1)
		if got := f.reads(qIssuesPath + "3"); got != 2 {
			t.Errorf("read the issue %d times, want 2: at once, and again after the burst", got)
		}
	})
}

func TestEventDuringRunGivesItemAnotherTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.runFor = 10 * time.Minute
		f.start()
		f.addWork(3)
		f.send("github.issues", 3)
		f.waitUntil(5 * time.Minute)
		f.send("github.issues", 3)
		f.waitUntil(time.Hour)
		f.checkStarts("issue-3 after 0s", "issue-3 after 10m0s")
	})
}

func TestEventGoesAfterAnswerAndBeforePolledWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.pauses.fail("worker", 0, "no token", time.Now())
		for _, number := range []int{3, 4, 5} {
			f.addWork(number)
		}
		// The poll finds all three.
		f.start()
		f.send("github.issues", 4)
		f.answered(5)
		f.waitUntil(time.Hour)
		f.checkOrder("issue-5 after 10m0s", "issue-4 after 10m0s", "issue-3 after 10m0s")
	})
}

func TestEventGetsAroundNoLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, func(a *fleet.Agent) { a.RateLimits = []fleet.RateLimit{{Limit: 1, Per: "6h"}} })
		f.start()
		f.addWork(3)
		f.addWork(4)
		f.send("github.issues", 3)
		f.send("github.issues", 4)
		f.waitUntil(12 * time.Hour)
		f.checkStarts("issue-3 after 0s", "issue-4 after 6h0m0s")
	})
}

func TestEventWithoutWorkQueuesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.pauses.fail("worker", 0, "no token", time.Now())
		f.start()
		f.found(1)
		f.gh.AddIssue(githubtest.Issue{Number: 3, Title: "Done", Labels: []string{"agent"}, State: "closed"})
		f.gh.AddIssue(githubtest.Issue{Number: 4, Labels: []string{"agent"}, IsPullRequest: true, Branch: "fix"})
		for _, number := range []int{2, 3, 4, 404} {
			f.send("github.issues", number)
		}
		f.checkQueued(1)
	})
}

func TestEventForUnwatchedItemMakesNoRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.start()
		before := len(f.gh.Requests())
		checkStatus(t, f.Server, newEvent("github.issues", "example/unwatched", `{"number":1}`), http.StatusAccepted)
		f.waitUntil(time.Minute)
		f.checkRequests(before)
	})
}

func TestEventsAreRefusedWhenTooManyWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.start()
		for number := 1000; number < 2100; number++ {
			f.send("github.issues", number)
		}
		event := func(number int) *http.Request {
			return newEvent("github.issues", qRepo, fmt.Sprintf(`{"number":%d}`, number))
		}
		// All were just read, so a second event for each waits.
		for number := 1000; number < 2024; number++ {
			checkStatus(t, f.Server, event(number), http.StatusAccepted)
		}
		checkStatus(t, f.Server, event(2024), http.StatusServiceUnavailable)
		checkStatus(t, f.Server, event(1000), http.StatusAccepted)
		f.waitUntil(time.Minute)
		checkStatus(t, f.Server, event(2024), http.StatusAccepted)
	})
}

func TestLastCheckOfCommitStartsWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, setPRs)
		f.start()
		f.waitUntil(time.Hour)
		const completed = `{"action":"completed","sha":"commit-1"}`
		pr := failingPR()
		pr.CheckRuns = append(pr.CheckRuns, githubtest.CheckRun{Name: "lint", Status: "in_progress"})
		f.gh.AddIssue(pr)
		f.sendData("github.check_run", completed)
		f.checkStarts()

		f.waitUntil(time.Hour + 5*time.Second)
		pr.CheckRuns[1].Status, pr.CheckRuns[1].Conclusion = "completed", "success"
		f.gh.AddIssue(pr)
		f.sendData("github.check_run", completed)
		f.waitUntil(2 * time.Hour)
		f.checkStarts("pr-7 after 1h0m30s")
	})
}

func TestCheckWithoutWork(t *testing.T) {
	for name, tt := range map[string]struct {
		data      string
		wantLists int
	}{
		"commit without a pull request": {`{"action":"completed","sha":"commit-2","numbers":[7]}`, 1},
		"check isn't completed":         {`{"action":"created","sha":"commit-1","numbers":[7]}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, setPRs)
				f.start()
				f.gh.AddIssue(failingPR())
				before := len(f.gh.Requests())
				f.sendData("github.check_run", tt.data)
				f.waitUntil(time.Hour)
				f.checkRequests(before + tt.wantLists)
				f.checkStarts()
			})
		})
	}
}

func setPaths(a *fleet.Agent) {
	a.QuestionIdentity = ""
	a.Reconciler = &fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}}}
	a.Prompt = "Audit {{.Data.Path}}"
}

func setBranch(a *fleet.Agent) {
	a.QuestionIdentity = ""
	a.Reconciler = &fleet.Reconciler{GitHubBranch: &fleet.GitHubBranchReconciler{}}
	a.Prompt = "Fix {{.Data.Branch}}"
}

// pushBroken makes commit the latest of main, with a failed check and one with lintStatus.
func (f *queueFixture) pushBroken(commit, lintStatus string, entries ...githubtest.TreeEntry) {
	f.gh.Push(commit, entries...)
	f.gh.SetChecks(commit, nil, []githubtest.CheckRun{
		{Name: "test", Status: "completed", Conclusion: "failure"},
		{Name: "lint", Status: lintStatus},
	})
}

func TestLastCheckOfDefaultBranchStartsFix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, setBranch)
		f.gh.Push("commit-1")
		f.start()
		f.waitUntil(time.Hour)
		const completed = `{"action":"completed","sha":"commit-2"}`
		f.pushBroken("commit-2", "in_progress")
		f.sendData("github.check_run", completed)
		f.checkStarts()

		f.waitUntil(time.Hour + time.Minute)
		f.pushBroken("commit-2", "completed")
		f.sendData("github.check_run", completed)
		f.checkStarts("fix-main-commit-2 after 1h1m0s")
	})
}

func TestCheckOnlyQueuesWhatHasItsCommit(t *testing.T) {
	const fix, pr = "fix-main-commit-3 after 1h0m0s", "pr-7 after 1h0m0s"
	type setters map[string]func(*fleet.Agent)
	all := setters{"main": setBranch, "ci": setPRs, "auditor": setPaths}
	for name, tt := range map[string]struct {
		agents setters
		commit string
		want   []string
	}{
		"latest commit":                        {setters{"main": setBranch}, "commit-3", []string{fix}},
		"older commit":                         {setters{"main": setBranch}, "commit-2", nil},
		"commit of another branch":             {setters{"main": setBranch}, "commit-1", nil},
		"latest commit, only pull requests":    {setters{"ci": setPRs}, "commit-3", nil},
		"latest commit, only audits":           {setters{"auditor": setPaths}, "commit-3", nil},
		"latest commit, all agents":            {all, "commit-3", []string{fix}},
		"commit of a pull request, all agents": {all, "commit-1", []string{pr}},
		"older commit of main, all agents":     {all, "commit-2", nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, nil)
				f.Config.Agents = map[string]fleet.Agent{}
				for agent, set := range tt.agents {
					a := questionAgent()
					set(&a)
					f.Config.Agents[agent] = a
				}
				f.gh.Push("commit-0")
				f.start()
				f.waitUntil(time.Hour)
				f.pushBroken("commit-2", "completed")
				f.pushBroken("commit-3", "completed", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"})
				// Its latest commit is commit-1.
				f.gh.AddIssue(failingPR())
				f.sendData("github.check_suite", fmt.Sprintf(`{"action":"completed","sha":%q}`, tt.commit))
				f.waitUntil(2 * time.Hour)
				f.checkStarts(tt.want...)
			})
		})
	}
}

func TestCheckQueuesFixWhenPullRequestsCantBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, setBranch)
		ci := questionAgent()
		setPRs(&ci)
		f.Config.Agents["ci"] = ci
		f.gh.Push("commit-1")
		f.start()
		f.waitUntil(time.Hour)
		f.pushBroken("commit-2", "completed")
		f.gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/" + qRepo + "/pulls", Times: 1})
		f.sendData("github.check_run", `{"action":"completed","sha":"commit-2"}`)
		f.checkStarts("fix-main-commit-2 after 1h0m0s")
	})
}

func TestPushQueuesAuditsOfDefaultBranch(t *testing.T) {
	audit := githubpaths.RunLabel("internal/a")
	for ref, want := range map[string][]string{
		"refs/heads/main":       {audit + " after 1h0m0s"},
		"refs/heads/agent/main": nil,
		"refs/tags/main":        nil,
	} {
		t.Run(ref, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, setPaths)
				f.gh.Push("commit-1")
				f.start()
				f.waitUntil(time.Hour)
				f.gh.Push("commit-2", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"})
				f.sendData("github.push", fmt.Sprintf(`{"ref":%q,"sha":"commit-2"}`, ref))
				f.waitUntil(2 * time.Hour)
				f.checkStarts(want...)
			})
		})
	}
}

func TestBurstOfPushesPollsOnceAndAgainAfterwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, setPaths)
		f.gh.Push("commit-1")
		f.start()
		const tree = "/repos/" + qRepo + "/git/trees/commit-1"
		before := f.reads(tree)
		for range 100 {
			f.sendData("github.push", `{"ref":"refs/heads/main","sha":"commit-1"}`)
		}
		f.waitUntil(time.Hour)
		if got := f.reads(tree) - before; got != 2 {
			t.Errorf("polled the repository %d times after 100 pushes, want 2", got)
		}
	})
}

// followUps counts the looks for an answer to the question of openQuestion.
func (f *queueFixture) followUps() (n int) {
	for _, r := range f.gh.Requests() {
		if r.Path == qIssuesPath+"3" && r.Token == "tok-asker" {
			n++
		}
	}
	return n
}

func TestAnswerGoesBeforeWorkOfOtherEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		answer := f.openQuestion()
		f.start()
		f.waitUntil(time.Hour + time.Minute)
		f.addWork(4)
		answer()
		checkStatus(t, f.Server, newEvent("github.issue_comment", "Example/App", `{"action":"created","number":3}`), http.StatusAccepted)
		f.send("github.issues", 4)
		f.waitUntil(2 * time.Hour)
		f.checkOrder("issue-3 after 1h1m0s", "issue-4 after 1h1m0s")
	})
}

func TestAnswerDuringRunIsReadRightAfterIt(t *testing.T) {
	for name, tt := range map[string]struct {
		queued []int
		want   []string
	}{
		"other work waits": {[]int{4, 5}, []string{"issue-4 after 0s", "issue-3 after 9m0s", "issue-5 after 18m0s"}},
		"queue is empty":   {[]int{4}, []string{"issue-4 after 0s", "issue-3 after 9m0s"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, nil)
				f.runFor = 9 * time.Minute
				answer := f.openQuestion()
				for _, number := range tt.queued {
					f.addWork(number)
				}
				f.start()
				f.waitUntil(8*time.Minute + 50*time.Second)
				before := f.followUps()
				answer()
				f.send("github.issue_comment", 3)
				f.waitUntil(9*time.Minute - time.Second)
				if got := f.followUps(); got != before {
					t.Errorf("looked for answers %d times during the run, want 0", got-before)
				}
				f.waitUntil(time.Hour)
				f.checkOrder(tt.want...)
			})
		})
	}
}

func TestAnswerRightAfterFollowUpGoesBeforeNextRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		answer := f.openQuestion()
		f.start()
		f.waitUntil(time.Hour + time.Minute)
		f.send("github.issue_comment", 3)
		f.waitUntil(time.Hour + time.Minute + 5*time.Second)
		answer()
		f.send("github.issue_comment", 3)
		f.checkStarts()
		f.addWork(4)
		f.send("github.issues", 4)
		f.checkOrder("issue-3 after 1h1m5s", "issue-4 after 1h1m5s")
	})
}

func TestAnswerFoundDuringLookupGoesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newQueueFixture(t, nil)
		f.start()
		f.waitUntil(time.Minute)
		unlock, err := f.lookups.Lock(t.Context(), "worker")
		if err != nil {
			t.Fatal(err)
		}
		f.found(1)
		synctest.Wait()
		f.answered(2)
		unlock()
		f.waitUntil(time.Hour)
		f.checkOrder("issue-2 after 1m0s", "issue-1 after 1m0s")
	})
}

func TestCommentsOfStrangerChangeNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.openQuestion()
		f.start()
		f.waitUntil(time.Hour + time.Second)
		before := f.followUps()
		for i := range 100 {
			f.gh.AddComment(3, githubtest.Comment{Author: "stranger", AuthorType: "User", AuthorAssociation: "NONE",
				Body: fmt.Sprintf("/answer --evil-%d", i), CreatedAt: time.Now()})
			f.send("github.issue_comment", 3)
		}
		f.waitUntil(time.Hour + time.Minute)
		// The last FollowUp before the burst was a second ago.
		if got := f.followUps() - before; got != 1 {
			t.Errorf("looked for answers %d times after 100 comments, want 1", got)
		}
		f.checkStarts()
		if f.queue.HasReady("worker", 0) {
			t.Error("work is queued, want none")
		}
		if _, ok := f.Questions.Get(qRepo, 3); !ok {
			t.Error("question is gone, want it open")
		}
		if body := f.gh.Issue(3).Body; body != "" {
			t.Errorf("issue body = %q, want it unchanged", body)
		}
	})
}

func TestCommentWithoutOpenQuestionStartsNoFollowUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		f.openQuestion()
		f.start()
		f.waitUntil(time.Hour + time.Minute)
		before := f.followUps()
		f.send("github.issue_comment", 1)
		f.waitUntil(time.Hour + 90*time.Second)
		if got := f.followUps() - before; got != 0 {
			t.Errorf("looked for answers %d times after a comment on another issue, want 0", got)
		}
	})
}

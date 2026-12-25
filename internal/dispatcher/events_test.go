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
	checkStatus(f.t, f.Server, newEvent(eventType, qRepo, fmt.Sprintf(`{"action":"edited","number":%d}`, number)), http.StatusAccepted)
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
		"unknown type":       {newEvent("github.push", "", "not JSON"), http.StatusAccepted},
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

func TestEventStartsWorkBetweenPolls(t *testing.T) {
	setPRs := func(a *fleet.Agent) {
		a.QuestionIdentity = ""
		a.Reconciler = &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}}
		a.Prompt = "Fix #{{.PR.Number}}"
	}
	failing := reviewablePR("commit-1")
	failing.Commits = []githubtest.Commit{{Parents: 1}}
	failing.CheckRuns = []githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure"}}
	for name, tt := range map[string]struct {
		agent     func(*fleet.Agent)
		item      githubtest.Issue
		eventType string
		want      string
	}{
		"issue":           {nil, githubtest.Issue{Number: 3, Title: "New", Labels: []string{"agent"}}, "github.issues", "issue-3 after 1h0m0s"},
		"pull request":    {setPRs, failing, "github.pull_request", "pr-7 after 1h0m0s"},
		"review":          {setPRs, failing, "github.pull_request_review", "pr-7 after 1h0m0s"},
		"commit to check": {setReviews, reviewablePR("commit-1"), "github.pull_request", "pr-7-commit-1 after 1h0m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newEventFixture(t, tt.agent)
				f.start()
				f.waitUntil(time.Hour)
				f.gh.AddIssue(tt.item)
				f.send(tt.eventType, tt.item.Number)
				f.checkStarts(tt.want)
			})
		})
	}
}

func TestBurstOfEventsStartsOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newEventFixture(t, nil)
		// Keeps the item in the queue.
		f.pauses.fail("worker", "no token", time.Now())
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
		f.pauses.fail("worker", "no token", time.Now())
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
		f.pauses.fail("worker", "no token", time.Now())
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

package dispatcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func getGroupRuns(t *testing.T, s *Server, key string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/groups/"+url.PathEscape(key), nil))
	return w
}

func groupRuns(t *testing.T, s *Server, key string) GroupRuns {
	t.Helper()
	w := getGroupRuns(t, s, key)
	if w.Code != http.StatusOK {
		t.Fatalf("GET group %q = %d %s, want 200", key, w.Code, w.Body)
	}
	var g GroupRuns
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func checkGroupRun(t *testing.T, g GroupRuns, status, errText string) {
	t.Helper()
	if len(g.Runs) != 1 || g.Runs[0].Status != status || g.Runs[0].Error != errText {
		t.Errorf("runs = %+v, want one that is %s with error %q", g.Runs, status, errText)
	}
}

func reconcileItem(t *testing.T, s *Server, item oneItem) {
	t.Helper()
	item.Repo = "example/app"
	s.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) { return item, nil }
	if _, err := s.Reconcile(t.Context(), "dev", false); err != nil {
		t.Fatal(err)
	}
}

func newGroupServer(t *testing.T, stateDir string) (*Server, *githubtest.GitHub) {
	t.Helper()
	agent := testAgent()
	agent.Prompt = "Work"
	agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
	agent.STSIdentity = "agents"
	s := newTestServer(t, stateDir, "dev", agent)
	s.GitHubAuth = identMinter{}
	gh := githubtest.New(t, "example/app", "tok-agents-for-dev")
	useGitHub(s, gh)
	return s, gh
}

var issue118 = oneItem{Label: "issue-118", Issue: &reconcile.Issue{Number: 118, Title: "Fix login", HTMLURL: "https://github.com/example/app/issues/118"}}

func TestGroupRunsKeepsRunsOfIssueAndPullRequest(t *testing.T) {
	const key = "example/app #118"
	dir := t.TempDir()
	s, _ := newGroupServer(t, dir)
	if g := groupRuns(t, s, key); g.Key != key || g.Runs == nil || len(g.Runs) != 0 {
		t.Errorf("group before its first run = %+v, want an empty list", g)
	}
	reconcileItem(t, s, issue118)
	if _, err := s.Dispatch(t.Context(), DispatchRequest{Agent: "dev", Label: "issue-118"}); err != nil {
		t.Fatal(err)
	}
	s.GitHubAuth = minterFunc(func() (string, error) { return "", errors.New("octo-sts 403") })
	reconcileItem(t, s, oneItem{Label: "pr-156", PR: &reconcile.PullRequest{Number: 156, Title: "Retry", HeadRef: "agent/issue-118", HTMLURL: "https://github.com/example/app/pull/156"}})

	s, _ = newGroupServer(t, dir)
	g := groupRuns(t, s, key)
	if g.Title != "Fix login" || g.URL != issue118.Issue.HTMLURL || g.PullRequest != 156 {
		t.Errorf("group = %+v, want the issue's title and URL, and pull request 156", g)
	}
	if len(g.Runs) != 2 {
		t.Fatalf("runs = %+v, want those that a reconciler started", g.Runs)
	}
	if r := g.Runs[0]; r.Label != "issue-118" || r.Status != "succeeded" || r.FinishedAt == nil {
		t.Errorf("first run = %+v, want issue-118 succeeded", r)
	}
	if r := g.Runs[1]; r.Label != "pr-156" || r.Status != "failed" || r.Error != "mint github token: octo-sts 403" {
		t.Errorf("second run = %+v, want pr-156 failed with its reason", r)
	}
}

func TestGroupRunsNameTheirWork(t *testing.T) {
	pr := &reconcile.PullRequest{Number: 156, HeadRef: "agent/issue-118"}
	for _, tt := range []struct {
		name, key string
		item      oneItem
		want      string
	}{
		{"issue", "example/app #118", issue118, "#118"},
		{"pull request of an issue", "example/app #118", oneItem{Label: "pr-156", PR: pr}, "PR #156"},
		{"review", "example/app #118", oneItem{Label: "pr-156-0a1b2c3", PR: pr}, "PR #156"},
		{"path audit", "example/app audits", oneItem{Label: "path-a", Session: "audits", Work: "internal/runner"}, "internal/runner"},
		{"control characters", "example/app audits", oneItem{Label: "path-a", Session: "audits", Work: "a\x1b[2J\u009b1m\n\u202eb"}, "a[2J1m b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, _ := newGroupServer(t, dir)
			reconcileItem(t, s, tt.item)
			s, _ = newGroupServer(t, dir)
			g := groupRuns(t, s, tt.key)
			checkGroupRun(t, g, "succeeded", "")
			if got := g.Runs[0].Work; got != tt.want {
				t.Errorf("work = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGroupRunsDropsOldestFinishedRuns(t *testing.T) {
	s, _ := newGroupServer(t, t.TempDir())
	const key = "example/app #118"
	s.updateGroup(t.Context(), key, func(g *GroupRuns) {
		for i := range maxGroupRuns {
			status := "succeeded"
			if i == 0 {
				status = "running"
			}
			g.Runs = append(g.Runs, RunRecord{Label: fmt.Sprint(i), ContainerName: fmt.Sprint(i), Status: status})
		}
	})
	reconcileItem(t, s, issue118)
	reconcileItem(t, s, issue118)
	runs := groupRuns(t, s, key).Runs
	if len(runs) != maxGroupRuns {
		t.Fatalf("%d runs, want %d", len(runs), maxGroupRuns)
	}
	if runs[0].Label != "0" || runs[1].Label != "3" {
		t.Errorf("list starts with runs %q and %q, want 0, still in progress, and 3", runs[0].Label, runs[1].Label)
	}
	if last := runs[len(runs)-1].Label; last != "issue-118" {
		t.Errorf("last run = %q, want issue-118", last)
	}
}

func TestGroupRunsFindsPullRequest(t *testing.T) {
	const pulls = "/repos/example/app/pulls"
	pr := func(number int, branch, state string) githubtest.Issue {
		return githubtest.Issue{Number: number, IsPullRequest: true, Branch: branch, State: state}
	}
	for _, tt := range []struct {
		name string
		prs  []githubtest.Issue
		fail bool
		want int
	}{
		{"newest of the issue's branch", []githubtest.Issue{
			pr(150, "agent/issue-118", "closed"), pr(156, "agent/issue-118", "open"), pr(157, "agent/issue-119", "open"),
		}, false, 156},
		{"none", []githubtest.Issue{pr(157, "agent/issue-119", "open")}, false, 0},
		{"failed lookup", []githubtest.Issue{pr(156, "agent/issue-118", "open")}, true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, gh := newGroupServer(t, t.TempDir())
			for _, p := range tt.prs {
				gh.AddIssue(p)
			}
			if tt.fail {
				gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: pulls, Times: 1})
			}
			reconcileItem(t, s, issue118)
			g := groupRuns(t, s, "example/app #118")
			if g.PullRequest != tt.want {
				t.Errorf("pull request = %d, want %d", g.PullRequest, tt.want)
			}
			checkGroupRun(t, g, "succeeded", "")
			if n := len(gh.Requests()); n != 1 {
				t.Errorf("%d requests to GitHub, want 1", n)
			}
		})
	}
}

func TestGroupRunsFailureDoesNotStopRun(t *testing.T) {
	dir := t.TempDir()
	s, _ := newGroupServer(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "groups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reconcileItem(t, s, issue118)
	if got := s.runs.list()[0]; got.Status != "succeeded" {
		t.Errorf("record = %+v, want succeeded", got)
	}
	if w := getGroupRuns(t, s, "example/app #118"); w.Code != http.StatusInternalServerError {
		t.Errorf("GET group = %d, want 500", w.Code)
	}
}

func TestGroupRunsAfterRestart(t *testing.T) {
	const key = "example/app #7"
	for name, test := range map[string]func(*testing.T, *restartFixture, *Server){
		"finished": func(t *testing.T, f *restartFixture, s *Server) {
			f.exit(1, 0)
			waitEnded(t, s, "claude")
			s, _, _ = f.start()
			checkGroupRun(t, groupRuns(t, s, key), "succeeded", "")
		},
		"picked up": func(t *testing.T, f *restartFixture, s *Server) {
			s, _, _ = f.start()
			g := groupRuns(t, s, key)
			checkGroupRun(t, g, "running", "")
			if g.Runs[0].Work != "#7" {
				t.Errorf("work = %q, want #7", g.Runs[0].Work)
			}
			if g.Runs[0].SessionID != "session:1" {
				t.Errorf("session = %q, want session:1", g.Runs[0].SessionID)
			}
			f.gh.AddIssue(githubtest.Issue{Number: 9, IsPullRequest: true, Branch: "agent/issue-7"})
			f.exit(1, 0)
			waitEnded(t, s, "claude")
			g = groupRuns(t, s, key)
			checkGroupRun(t, g, "succeeded", "")
			if g.PullRequest != 9 {
				t.Errorf("pull request = %d, want 9", g.PullRequest)
			}
		},
		"interrupted": func(t *testing.T, f *restartFixture, s *Server) {
			f.host.restartRex()
			s, _, _ = f.start()
			checkGroupRun(t, groupRuns(t, s, key), "failed", errInterrupted)
		},
		"interrupted before it was saved": func(t *testing.T, f *restartFixture, s *Server) {
			f.crash()
			if err := os.Remove(f.savedRun()); err != nil {
				t.Fatal(err)
			}
			s, _, _ = f.start()
			checkGroupRun(t, groupRuns(t, s, key), "failed", errInterrupted)
		},
		"interrupted and known once Rex answers": func(t *testing.T, f *restartFixture, s *Server) {
			f.host.set(func() { f.host.failLs = true })
			s, ctx, _ := f.start()
			checkGroupRun(t, groupRuns(t, s, key), "running", "")
			f.host.set(func() {
				f.host.failLs = false
				clear(f.host.sessions)
			})
			s.checkRuns(ctx)
			checkGroupRun(t, groupRuns(t, s, key), "failed", errInterrupted)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				f.shareSession()
				s, ctx, _ := f.start()
				f.run(ctx, s, 7)
				time.Sleep(time.Second)
				test(t, f, s)
			})
		})
	}
}

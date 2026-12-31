package discovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubbranch"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubprs"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const interval = time.Minute

// minter gives another token on each call.
type minter struct{ calls []string }

func (m *minter) Token(_ context.Context, req githubauth.TokenRequest) (string, error) {
	m.calls = append(m.calls, req.Repo+" as "+req.Identity)
	if req.Agent != "" {
		return "", fmt.Errorf("observer token requested for agent %q", req.Agent)
	}
	return fmt.Sprintf("tok-%d", len(m.calls)), nil
}

// fixture polls a fake GitHub in a synctest bubble, and works on what it queues.
type fixture struct {
	t      *testing.T
	auth   *minter
	router *Router

	mu      sync.Mutex
	started []string
}

// start polls h for agents right away, and again after each interval. Without work, each key is done at once.
func start(t *testing.T, h http.Handler, agents map[string]fleet.Agent, work func(workqueue.WorkKey) error) *fixture {
	t.Helper()
	auth := &minter{}
	f := startWith(t, h, auth, agents, work)
	f.auth = auth
	return f
}

func startWith(t *testing.T, h http.Handler, auth githubauth.Minter, agents map[string]fleet.Agent, work func(workqueue.WorkKey) error) *fixture {
	t.Helper()
	queue, err := workqueue.Open(filepath.Join(t.TempDir(), "workqueue.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, router: NewRouter(queue)}
	f.setAgents(agents)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		synctest.Wait()
	})
	client := &github.Client{HTTPClient: &http.Client{Transport: githubtest.Transport(h)}}
	go NewPoller(f.router, client, auth, "reader").Run(ctx, interval)
	go queue.Run(ctx, func(_ context.Context, key workqueue.WorkKey, _ int) error {
		if key.Source != Source {
			t.Errorf("source of %+v = %q, want %q", key, key.Source, Source)
		}
		f.mu.Lock()
		f.started = append(f.started, key.Agent+" "+key.Key)
		f.mu.Unlock()
		if work == nil {
			return nil
		}
		return work(key)
	})
	time.Sleep(time.Second)
	return f
}

func (f *fixture) setAgents(agents map[string]fleet.Agent) {
	f.router.SetAgents(f.t.Context(), agents, func(_ string, a fleet.Agent) (reconcile.Matcher, error) {
		switch client := (&github.Client{}); {
		case a.Reconciler.GitHubIssues != nil:
			return githubissues.New(a.Reconciler.GitHubIssues, client), nil
		case a.Reconciler.GitHubPRs != nil:
			return githubprs.New(a.Reconciler.GitHubPRs, client), nil
		case a.Reconciler.GitHubPaths != nil:
			return &githubpaths.Source{PathsFor: a.Reconciler.GitHubPaths.PathsFor}, nil
		case a.Reconciler.GitHubBranch != nil:
			return githubbranch.New(a.Reconciler.GitHubBranch, client), nil
		}
		return nil, errors.New("no reconciler")
	})
}

// checkStarted checks the work that started since the last check. The order of different agents or
// repositories doesn't matter.
func (f *fixture) checkStarted(want ...string) {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	agentAndRepo := func(s string) string { return s[:strings.LastIndex(s, "/")] }
	slices.SortStableFunc(f.started, func(a, b string) int { return strings.Compare(agentAndRepo(a), agentAndRepo(b)) })
	if !slices.Equal(f.started, want) {
		f.t.Errorf("started work = %q, want %q", f.started, want)
	}
	f.started = nil
}

func issuesAgent(label string, repos ...string) fleet.Agent {
	return fleet.Agent{Repos: repos, Reconciler: &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: label}}}
}

func prsAgent(repos ...string) fleet.Agent {
	return fleet.Agent{Repos: repos, Reconciler: &fleet.Reconciler{GitHubPRs: &fleet.GitHubPRsReconciler{BranchPrefix: "agent/"}}}
}

func pathsAgent(repos ...string) fleet.Agent {
	return fleet.Agent{Repos: repos, Reconciler: &fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}}}}
}

func branchAgent(repos ...string) fleet.Agent {
	return fleet.Agent{Repos: repos, Reconciler: &fleet.Reconciler{GitHubBranch: &fleet.GitHubBranchReconciler{}}}
}

func exampleApp(t *testing.T) *githubtest.GitHub {
	gh := githubtest.New(t, "example/app", "")
	gh.AddIssue(githubtest.Issue{Number: 7, Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 8})
	gh.AddIssue(githubtest.Issue{Number: 9, IsPullRequest: true, Branch: "agent/issue-5", HeadSHA: "sha"})
	return gh
}

func paths(gh *githubtest.GitHub) (out []string) {
	for _, r := range gh.Requests() {
		out = append(out, r.Path)
	}
	return out
}

func TestAgentsShareOneRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := exampleApp(t)
		f := start(t, gh, map[string]fleet.Agent{
			"ci":    prsAgent("example/app"),
			"fixer": issuesAgent("agent", "Example/App"),
		}, nil)
		f.checkStarted("ci example/app/pr-9", "fixer Example/App/issue-7")

		want := []string{"/repos/example/app/issues", "/repos/example/app/pulls"}
		if got := paths(gh); !slices.Equal(got, want) {
			t.Errorf("requests = %q, want %q", got, want)
		}
		if want := []string{"example/app as reader"}; !slices.Equal(f.auth.calls, want) {
			t.Errorf("minted tokens = %q, want %q", f.auth.calls, want)
		}
	})
}

func TestReadsOnlyWhatAgentsNeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := exampleApp(t)
		gh.Push("commit-1", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"})
		idle := fleet.Agent{Repos: []string{"example/app"}, Schedule: "1h"}
		f := start(t, gh, map[string]fleet.Agent{"auditor": pathsAgent("example/app"), "idle": idle}, nil)
		f.checkStarted("auditor " + reconcile.ItemKey("example/app", githubpaths.RunLabel("internal/a")))

		want := []string{"/repos/example/app", "/repos/example/app/git/ref/heads/main", "/repos/example/app/git/trees/commit-1"}
		if got := paths(gh); !slices.Equal(got, want) {
			t.Errorf("requests = %q, want %q", got, want)
		}
	})
}

func TestDefaultBranchIsReadWithoutItsTree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := exampleApp(t)
		gh.Push("commit-1")
		f := start(t, gh, map[string]fleet.Agent{"main": branchAgent("example/app")}, nil)
		f.checkStarted("main example/app/fix-main-commit-1")

		want := []string{"/repos/example/app", "/repos/example/app/git/ref/heads/main"}
		if got := paths(gh); !slices.Equal(got, want) {
			t.Errorf("requests = %q, want %q", got, want)
		}
	})
}

func TestUnchangedListsAreOfferedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &githubtest.ETags{GitHub: githubtest.New(t, "o/r", "")}
		var want []string
		for n := range 101 {
			gh.AddIssue(githubtest.Issue{Number: n + 1})
			want = append(want, fmt.Sprintf("fixer o/r/issue-%d", n+1))
		}
		f := start(t, gh, map[string]fleet.Agent{"fixer": issuesAgent("", "o/r")}, nil)
		f.checkStarted(want...)
		if gh.Charged != 3 {
			t.Errorf("first poll: requests that use rate limit = %d, want 2 pages of issues and 1 of pull requests", gh.Charged)
		}

		time.Sleep(interval)
		f.checkStarted(want...)
		if gh.Charged != 3 {
			t.Errorf("second poll: requests that use rate limit = %d, want none", gh.Charged-3)
		}
	})
}

func TestPollKeepsDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := start(t, exampleApp(t), map[string]fleet.Agent{"fixer": issuesAgent("agent", "example/app")},
			func(workqueue.WorkKey) error { return workqueue.RequeueAt(time.Now().Add(10*interval + interval/2)) })
		f.checkStarted("fixer example/app/issue-7")
		time.Sleep(10 * interval)
		f.checkStarted()
		time.Sleep(interval)
		f.checkStarted("fixer example/app/issue-7")
	})
}

func TestFailingRepositoryDoesNotStopOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broken, app := githubtest.New(t, "example/broken", ""), exampleApp(t)
		broken.AddIssue(githubtest.Issue{Number: 1, Labels: []string{"agent"}})
		broken.AddIssue(githubtest.Issue{Number: 2, IsPullRequest: true, Branch: "agent/issue-1"})
		// Without the pull requests, issue 1 looks like work.
		broken.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/example/broken/pulls", Times: 1})
		mux := http.NewServeMux()
		mux.Handle("/repos/example/broken/", broken)
		mux.Handle("/", app)
		f := start(t, mux, map[string]fleet.Agent{"fixer": issuesAgent("agent", "example/broken", "example/app")}, nil)
		f.checkStarted("fixer example/app/issue-7")

		broken.AddIssue(githubtest.Issue{Number: 3, Labels: []string{"agent"}})
		time.Sleep(interval)
		f.checkStarted("fixer example/app/issue-7", "fixer example/broken/issue-3")
	})
}

func TestTruncatedTreeOnlyStopsAudits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := exampleApp(t)
		gh.Push("commit-1")
		mux := http.NewServeMux()
		mux.Handle("/", gh)
		mux.HandleFunc("/repos/example/app/git/trees/commit-1", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"sha": "commit-1", "truncated": true, "tree": [{"path": "internal/a", "type": "tree", "sha": "s"}]}`)
		})
		f := start(t, mux, map[string]fleet.Agent{"auditor": pathsAgent("example/app"), "fixer": issuesAgent("agent", "example/app"), "main": branchAgent("example/app")}, nil)
		f.checkStarted("fixer example/app/issue-7", "main example/app/fix-main-commit-1")
	})
}

func TestRefusedTokenIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &githubtest.ETags{GitHub: exampleApp(t), Refused: "tok-1"}
		f := start(t, gh, map[string]fleet.Agent{"fixer": issuesAgent("agent", "example/app")}, nil)
		f.checkStarted()
		time.Sleep(interval)
		f.checkStarted("fixer example/app/issue-7")
	})
}

func TestReadsWithoutTokenWithoutAuth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := exampleApp(t)
		f := startWith(t, gh, nil, map[string]fleet.Agent{"ci": prsAgent("example/app")}, nil)
		f.checkStarted("ci example/app/pr-9")
		for _, r := range gh.Requests() {
			if r.Token != "" {
				t.Errorf("%s has token %q, want none", r.Path, r.Token)
			}
		}
	})
}

func TestSetAgentsWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := start(t, exampleApp(t), map[string]fleet.Agent{"fixer": issuesAgent("agent", "example/app")}, nil)
		f.checkStarted("fixer example/app/issue-7")
		f.setAgents(map[string]fleet.Agent{
			"broken": {Repos: []string{"example/app"}, Reconciler: &fleet.Reconciler{}},
			"ci":     prsAgent("example/app"),
		})
		time.Sleep(interval)
		f.checkStarted("ci example/app/pr-9")
	})
}

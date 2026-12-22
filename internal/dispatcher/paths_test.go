package dispatcher

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReconcileGitHubPathsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	treeJSON := `{
		"sha": "root-1",
		"truncated": false,
		"tree": [
			{"path": "cmd/hl-agentd", "type": "tree", "sha": "sha-cmd-1"},
			{"path": "internal/dispatcher", "type": "tree", "sha": "sha-disp-1"}
		]
	}`

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"default_branch": "main"}`
			if strings.HasSuffix(r.URL.Path, "/git/ref/heads/main") {
				body = `{"object": {"type": "commit", "sha": "commit-1"}}`
			}
			if strings.HasSuffix(r.URL.Path, "/git/trees/commit-1") {
				body = treeJSON
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	var prompts []string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 0},
		run: func(req runner.RunRequest) {
			// Command is ["claude", "-p", <prompt>, ...settings].
			prompts = append(prompts, req.Command[2])
		},
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	newServer := func() *Server {
		return &Server{
			Config: fleet.Config{
				Host:      "mini01",
				Network:   "hl-agents",
				ProxyPort: 3128,
				WorkDir:   filepath.Join(dir, "work"),
				StateDir:  stateDir,
				Agents: map[string]fleet.Agent{
					"auditor": {
						Image:         "ghcr.io/pdeslaur/agent-claude:latest",
						Command:       []string{"claude", "-p"},
						Repos:         []string{"pdeslaur/hl-agents"},
						TTL:           "10m",
						DailyCap:      10,
						DailyAttempts: 2,
						Trigger: &fleet.Trigger{
							GitHubPaths: &fleet.GitHubPathsTrigger{
								Paths: []string{"internal/*", "cmd/*"},
							},
						},
						Prompt: "Audit {{.Data.Path}}@{{.Data.TreeSHA}} on {{.Branch}}",
					},
				},
			},
			Runner: fr,
			Quotas: qs,
			SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
				return &reconcile.GitHubPathsSource{
					Paths: tr.GitHubPaths.Paths,
					Poller: &reconcile.GitHubPoller{
						Client: &github.Client{
							APIURL:     "https://api.github.example",
							HTTPClient: httpClient,
						},
					},
				}, nil
			},
			now: func() time.Time { return now },
		}
	}

	srv := newServer()

	// Poll 1: audits internal/dispatcher.
	rec, err := srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("poll 1: rec=%+v err=%v", rec, err)
	}
	now = now.Add(time.Hour)

	// Poll 2: audits cmd/hl-agentd.
	rec, err = srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("poll 2: rec=%+v err=%v", rec, err)
	}
	now = now.Add(time.Hour)

	// Poll 3: all paths unchanged -> returns nil and boots no microVM.
	rec, err = srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec != nil {
		t.Fatalf("poll 3: rec=%+v err=%v, want (nil, nil)", rec, err)
	}

	// Verify state file exists under StateDir/paths/auditor.json.
	if _, err := os.Stat(PathsFile(stateDir, "auditor")); err != nil {
		t.Fatalf("expected path state file: %v", err)
	}

	// Restarting with a fresh Server instance still skips unchanged paths.
	srv2 := newServer()
	rec, err = srv2.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec != nil {
		t.Fatalf("after restart (unchanged): rec=%+v err=%v, want (nil, nil)", rec, err)
	}

	// Tree SHA changes for internal/dispatcher -> audits again.
	treeJSON = `{
		"sha": "root-2",
		"truncated": false,
		"tree": [
			{"path": "cmd/hl-agentd", "type": "tree", "sha": "sha-cmd-1"},
			{"path": "internal/dispatcher", "type": "tree", "sha": "sha-disp-2"}
		]
	}`
	rec, err = srv2.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("after change: rec=%+v err=%v", rec, err)
	}

	wantPrompts := []string{
		"Audit internal/dispatcher@sha-disp-1 on main",
		"Audit cmd/hl-agentd@sha-cmd-1 on main",
		"Audit internal/dispatcher@sha-disp-2 on main",
	}
	if strings.Join(prompts, "\n") != strings.Join(wantPrompts, "\n") {
		t.Fatalf("prompts =\n%s\nwant:\n%s", strings.Join(prompts, "\n"), strings.Join(wantPrompts, "\n"))
	}
}

func TestReconcileGitHubPathsFailureAndDailyAttemptsPerPath(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"default_branch": "main"}`
			if strings.HasSuffix(r.URL.Path, "/git/ref/heads/main") {
				body = `{"object": {"type": "commit", "sha": "commit-1"}}`
			}
			if strings.HasSuffix(r.URL.Path, "/git/trees/commit-1") {
				body = `{
					"sha": "root-1",
					"truncated": false,
					"tree": [
						{"path": "internal/a", "type": "tree", "sha": "sha-a"},
						{"path": "internal/b", "type": "tree", "sha": "sha-b"}
					]
				}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	var seenLabels []string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 1},
		run: func(req runner.RunRequest) {
			seenLabels = append(seenLabels, req.Label)
		},
	}

	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			StateDir:  stateDir,
			Agents: map[string]fleet.Agent{
				"auditor": {
					Image:         "ghcr.io/pdeslaur/agent-claude:latest",
					Command:       []string{"claude", "-p"},
					Repos:         []string{"pdeslaur/hl-agents"},
					TTL:           "10m",
					DailyCap:      10,
					DailyAttempts: 1,
					Trigger: &fleet.Trigger{
						GitHubPaths: &fleet.GitHubPathsTrigger{
							Paths: []string{"internal/*"},
						},
					},
					Prompt: "Audit {{.Data.Path}}",
				},
			},
		},
		Runner: fr,
		Quotas: qs,
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			return &reconcile.GitHubPathsSource{
				Paths: tr.GitHubPaths.Paths,
				Poller: &reconcile.GitHubPoller{
					Client: &github.Client{
						APIURL:     "https://api.github.example",
						HTTPClient: httpClient,
					},
				},
			}, nil
		},
	}

	// Poll 1: internal/a fails (exit 1) -> SHA is NOT recorded, attempt 1/1 used for internal/a.
	rec, err := srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "failed" {
		t.Fatalf("poll 1: rec=%+v err=%v", rec, err)
	}
	st, err := reconcile.OpenPathStore(PathsFile(stateDir, "auditor"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Get("pdeslaur/hl-agents", "internal/a"); ok {
		t.Fatal("failed run should not record tree SHA")
	}

	// Poll 2: internal/a hit dailyAttempts=1, so internal/b is offered next (separate attempt counter).
	fr.result.ExitCode = 0
	rec, err = srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("poll 2: rec=%+v err=%v", rec, err)
	}

	if len(seenLabels) != 2 || seenLabels[0] != reconcile.PathLabel("internal/a") || seenLabels[1] != reconcile.PathLabel("internal/b") {
		t.Fatalf("seenLabels = %v, want [%s %s]", seenLabels, reconcile.PathLabel("internal/a"), reconcile.PathLabel("internal/b"))
	}
}

func TestReconcileGitHubPathsPreviousCommit(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Every commit changes the folder.
	branchCommit := "c1"
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"default_branch": "main"}`
			if strings.HasSuffix(r.URL.Path, "/git/ref/heads/main") {
				body = `{"object": {"type": "commit", "sha": "` + branchCommit + `"}}`
			}
			if _, commit, ok := strings.Cut(r.URL.Path, "/git/trees/"); ok {
				body = `{"sha": "` + commit + `", "tree": [{"path": "docs", "type": "tree", "sha": "tree-` + commit + `"}]}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}

	var prompt, duringRun string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1"},
		run: func(req runner.RunRequest) {
			prompt = req.Command[2]
			if duringRun != "" {
				branchCommit = duringRun
			}
		},
	}
	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			StateDir:  stateDir,
			Agents: map[string]fleet.Agent{
				"docs": {
					Image:         "ghcr.io/example/agent-claude:latest",
					Command:       []string{"claude", "-p"},
					Repos:         []string{"example/app"},
					TTL:           "10m",
					DailyCap:      10,
					DailyAttempts: 10,
					Trigger:       &fleet.Trigger{GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"docs"}}},
					Prompt:        "{{if .Data.PreviousCommit}}{{.Data.PreviousCommit}}..{{.Data.Commit}}{{else}}first {{.Data.Commit}}{{end}}",
				},
			},
		},
		Runner: fr,
		Quotas: qs,
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			return &reconcile.GitHubPathsSource{
				Paths: tr.GitHubPaths.Paths,
				Poller: &reconcile.GitHubPoller{
					Client: &github.Client{APIURL: "https://api.github.example", HTTPClient: httpClient},
				},
			}, nil
		},
	}

	for _, step := range []struct {
		name       string
		branch     string // the branch's commit when the folder is picked
		duringRun  string // the commit it moves to during the run
		exitCode   int
		wantPrompt string
	}{
		{name: "failed first run", branch: "c1", exitCode: 1, wantPrompt: "first c1"},
		{name: "first run", branch: "c1", wantPrompt: "first c1"},
		{name: "branch moves during the run", branch: "c2", duringRun: "c3", wantPrompt: "c1..c2"},
		{name: "failed run", branch: "c3", exitCode: 1, wantPrompt: "c2..c3"},
		{name: "after the failed run", branch: "c4", wantPrompt: "c2..c4"},
	} {
		branchCommit, duringRun, fr.result.ExitCode = step.branch, step.duringRun, step.exitCode
		prompt = ""
		wantStatus := "succeeded"
		if step.exitCode != 0 {
			wantStatus = "failed"
		}
		rec, err := srv.Reconcile(context.Background(), "docs", false)
		if err != nil || rec == nil || rec.Status != wantStatus {
			t.Fatalf("%s: Reconcile() = %+v, %v, want status %s", step.name, rec, err, wantStatus)
		}
		if prompt != step.wantPrompt {
			t.Errorf("%s: prompt = %q, want %q", step.name, prompt, step.wantPrompt)
		}
	}
}

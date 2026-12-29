package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type fakeRunner struct {
	lastReq runner.RunRequest
	result  runner.RunResult
	err     error
	// run, when set, sees each request while the run is going.
	run func(runner.RunRequest)
}

func (f *fakeRunner) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	f.lastReq = req
	if f.run != nil {
		f.run(req)
	}
	return f.result, f.err
}

// testAgent returns an agent that can run. Tests change what they are about.
func testAgent() fleet.Agent {
	return fleet.Agent{
		CLIs: []fleet.CLI{{
			Image:   "ghcr.io/example/agent-claude:latest",
			Command: []string{"claude", "-p"},
		}},
		Repos:         []string{"example/app"},
		TTL:           "10m",
		RateLimits:    []fleet.RateLimit{{Limit: 10, Per: "24h"}},
		DailyAttempts: 2,
	}
}

// newTestServer returns a server with one agent and a fakeRunner. Change its fields before it starts anything. A second
// server on the same stateDir acts as a restart.
func newTestServer(t *testing.T, stateDir, agentName string, agent fleet.Agent) *Server {
	t.Helper()
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		Config: fleet.Config{
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(stateDir, "work"),
			StateDir:  stateDir,
			Agents:    map[string]fleet.Agent{agentName: agent},
		},
		Runner: &fakeRunner{},
		Quotas: qs,
	}
}

// runsCounted returns how many of the agent's runs in the last 24 hours count toward its rateLimits.
func runsCounted(s *Server, agent string) int {
	return s.Quotas.Used(agent, []quota.Window{{Limit: 1, Per: 24 * time.Hour}})[0]
}

// countRuns counts n runs of the agent, without starting them.
func countRuns(t *testing.T, s *Server, agent string, n int) {
	t.Helper()
	for range n {
		if _, err := s.Quotas.StartRun(agent, []quota.Window{{Limit: 1000, Per: 24 * time.Hour}}); err != nil {
			t.Fatal(err)
		}
	}
}

// useGitHub sends every GitHub request of s to gh, through the real client.
func useGitHub(s *Server, gh *githubtest.GitHub) {
	s.GitHub = &github.Client{HTTPClient: gh.HTTPClient()}
}

func mountAt(req runner.RunRequest, guestPath string) (runner.Mount, bool) {
	for _, m := range req.Mounts {
		if m.GuestPath == guestPath {
			return m, true
		}
	}
	return runner.Mount{}, false
}

func mountsNamed(req runner.RunRequest, name string) []runner.Mount {
	var out []runner.Mount
	for _, m := range req.Mounts {
		if m.Name == name {
			out = append(out, m)
		}
	}
	return out
}

func TestDispatchQuotaAndValidation(t *testing.T) {
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
	}

	agent := testAgent()
	agent.RateLimits = []fleet.RateLimit{{Limit: 1, Per: "24h"}}
	srv := newTestServer(t, t.TempDir(), "sweeper", agent)
	srv.Runner = fr
	h := srv.Handler(context.Background())

	body, _ := json.Marshal(DispatchRequest{Agent: "sweeper", Repo: "other/repo"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disallowed repo status = %d, want 400", rec.Code)
	}

	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-1"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("first run status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if fr.lastReq.ProxyURL != "http://sweeper:x@hl-agents-proxy:3128" {
		t.Errorf("ProxyURL = %q", fr.lastReq.ProxyURL)
	}

	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-2"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second run status = %d, want 429", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/runs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs status = %d", rec.Code)
	}
	var runs []RunRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil || len(runs) != 1 || runs[0].Status != "succeeded" {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
}

type fakeMinter struct {
	token string
	err   error
	req   githubauth.TokenRequest
}

func (f *fakeMinter) Token(_ context.Context, req githubauth.TokenRequest) (string, error) {
	f.req = req
	return f.token, f.err
}

func TestDispatchGitHubAuth(t *testing.T) {
	t.Run("mints token and injects git credential env", func(t *testing.T) {
		fr := &fakeRunner{
			result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
		}
		fm := &fakeMinter{token: "ghs_ephemeral"}
		agent := testAgent()
		agent.Repos = []string{"pdeslaur/hl-agents"}
		agent.STSIdentity = "hl-agents"
		srv := newTestServer(t, t.TempDir(), "claude", agent)
		srv.Runner = fr
		srv.GitHubAuth = fm

		rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "claude", Label: "run-1"})
		if err != nil {
			t.Fatalf("Dispatch() error = %v", err)
		}
		if rec.Status != "succeeded" {
			t.Fatalf("status = %q, err = %q", rec.Status, rec.Error)
		}
		if want := (githubauth.TokenRequest{Agent: "claude", Repo: "pdeslaur/hl-agents", Identity: "hl-agents"}); fm.req != want {
			t.Errorf("minter called with %+v, want %+v", fm.req, want)
		}
		if fr.lastReq.ExtraEnv["GH_TOKEN"] != "ghs_ephemeral" {
			t.Errorf("GH_TOKEN = %q, want ghs_ephemeral", fr.lastReq.ExtraEnv["GH_TOKEN"])
		}
		if fr.lastReq.ExtraEnv["GIT_CONFIG_COUNT"] != "1" ||
			fr.lastReq.ExtraEnv["GIT_CONFIG_KEY_0"] != "credential.https://github.com.helper" ||
			fr.lastReq.ExtraEnv["GIT_CONFIG_VALUE_0"] != "!gh auth git-credential" {
			t.Errorf("unexpected git config env: %+v", fr.lastReq.ExtraEnv)
		}
	})

	t.Run("fails when minter is not configured", func(t *testing.T) {
		agent := testAgent()
		agent.STSIdentity = "hl-agents"
		srv := newTestServer(t, t.TempDir(), "claude", agent)
		srv.GitHubAuth = nil
		rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "claude", Label: "run-2"})
		if err != nil {
			t.Fatalf("Dispatch() error = %v", err)
		}
		if rec.Status != "failed" || !strings.Contains(rec.Error, "SPIRE GitHub auth is not configured") {
			t.Fatalf("expected missing minter failure, got %+v", rec)
		}
	})

	t.Run("fails when minter returns error", func(t *testing.T) {
		agent := testAgent()
		agent.STSIdentity = "hl-agents"
		srv := newTestServer(t, t.TempDir(), "claude", agent)
		srv.GitHubAuth = &fakeMinter{err: errors.New("octo-sts 403")}
		rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "claude", Label: "run-3"})
		if err != nil {
			t.Fatalf("Dispatch() error = %v", err)
		}
		if rec.Status != "failed" || !strings.Contains(rec.Error, "octo-sts 403") {
			t.Fatalf("expected minter failure, got %+v", rec)
		}
	})
}

type fakeSource struct {
	item *reconcile.WorkItem
}

func (f *fakeSource) Next(_ context.Context, _ []string, _ reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	if f.item != nil && skip(f.item.Repo, f.item.Label) {
		return nil, nil
	}
	return f.item, nil
}

func TestReconcileWithReconciler(t *testing.T) {
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
	}
	fs := &fakeSource{}

	agent := testAgent()
	agent.CLIs[0].Command = nil
	agent.Repos = []string{"pdeslaur/hl-agents", "pdeslaur/hl"}
	agent.DailyAttempts = 1
	agent.STSIdentity = "hl-agents"
	agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: "agent"}}
	agent.Prompt = "Fix #{{.Issue.Number}} ({{.Issue.Title}}) in {{.Repo}} on {{.Branch}} and open a PR with Closes #{{.Issue.Number}}."
	srv := newTestServer(t, t.TempDir(), "worker", agent)
	srv.Config.StateDir = "" // without it, the only setting is skipWarning
	srv.Runner = fr
	srv.GitHubAuth = &fakeMinter{token: "ghs_reconcile"}
	srv.SourceFor = func(tr *fleet.Reconciler) (reconcile.Source, error) {
		if tr.GitHubIssues == nil || tr.GitHubIssues.Label != "agent" {
			t.Errorf("unexpected reconciler: %+v", tr)
		}
		return fs, nil
	}
	h := srv.Handler(context.Background())

	body, _ := json.Marshal(ReconcileRequest{Agent: "worker"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reconcile", bytes.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("empty reconcile status = %d, want 204", rec.Code)
	}
	if runsCounted(srv, "worker") != 0 {
		t.Fatalf("quota used = %d, want 0", runsCounted(srv, "worker"))
	}

	iss := &reconcile.Issue{
		Number:  42,
		Title:   "Add flag",
		Body:    "Please add --foo",
		HTMLURL: "https://github.com/pdeslaur/hl/issues/42",
	}
	fs.item = &reconcile.WorkItem{
		Repo:   "pdeslaur/hl",
		Label:  "issue-42",
		Branch: "agent/issue-42",
		Issue:  iss,
		Data:   iss,
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reconcile", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if fr.lastReq.Label != "issue-42" {
		t.Errorf("label = %q, want issue-42", fr.lastReq.Label)
	}
	if len(fr.lastReq.Command) != 4 || !strings.Contains(fr.lastReq.Command[0], "Closes #42") ||
		!slices.Equal(fr.lastReq.Command[1:], []string{"--dangerously-skip-permissions", "--settings", skipWarning}) {
		t.Errorf("unexpected command: %v", fr.lastReq.Command)
	}
	if fr.lastReq.ExtraEnv["GIT_AUTHOR_NAME"] != "hl-agents[bot]" {
		t.Errorf("GIT_AUTHOR_NAME = %q, want hl-agents[bot]", fr.lastReq.ExtraEnv["GIT_AUTHOR_NAME"])
	}
	if runsCounted(srv, "worker") != 1 {
		t.Fatalf("quota used = %d, want 1", runsCounted(srv, "worker"))
	}

	// The item used its only attempt of the day, so it's passed over.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reconcile", bytes.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second attempt status = %d, want 204", rec.Code)
	}
	if runsCounted(srv, "worker") != 1 {
		t.Fatalf("quota used = %d, want 1", runsCounted(srv, "worker"))
	}
}

// skipWarning is the --settings of a Claude Code run that skips permissions and needs nothing else.
const skipWarning = `{"skipDangerousModePermissionPrompt":true}`

func TestDispatchModel(t *testing.T) {
	fr := &fakeRunner{}
	worker := testAgent()
	worker.CLIs[0].Command = []string{"claude"}
	worker.CLIs[0].Model = "opus"
	worker.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
	worker.Prompt = "Fix #{{.Issue.Number}}"
	srv := newTestServer(t, t.TempDir(), "worker", worker)
	noModel := testAgent()
	noModel.CLIs[0].Model = ""
	srv.Config.Agents["default"] = noModel
	srv.Config.StateDir = "" // without it, the only setting is skipWarning
	srv.Runner = fr
	srv.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) {
		iss := &reconcile.Issue{Number: 7}
		return &fakeSource{item: &reconcile.WorkItem{Repo: "example/app", Label: "issue-7", Issue: iss, Data: iss}}, nil
	}
	ctx := context.Background()

	// A scheduled run adds the model after the prompt.
	rec, err := srv.Reconcile(ctx, "worker", false)
	if err != nil {
		t.Fatalf("Reconcile() = %v", err)
	}
	if want := []string{"claude", "Fix #7", "--dangerously-skip-permissions", "--model", "opus", "--settings", skipWarning}; !slices.Equal(fr.lastReq.Command, want) {
		t.Errorf("scheduled command = %q, want %q", fr.lastReq.Command, want)
	}
	if rec.Model != "opus" {
		t.Errorf("scheduled record model = %q, want opus", rec.Model)
	}

	// A manual run with its own command keeps the model.
	rec2, err := srv.Dispatch(ctx, DispatchRequest{Agent: "worker", Command: []string{"claude", "-p", "hi"}})
	if err != nil {
		t.Fatalf("Dispatch() = %v", err)
	}
	if want := []string{"claude", "-p", "hi", "--dangerously-skip-permissions", "--model", "opus", "--settings", skipWarning}; !slices.Equal(fr.lastReq.Command, want) {
		t.Errorf("manual command = %q, want %q", fr.lastReq.Command, want)
	}
	if rec2.Model != "opus" {
		t.Errorf("manual record model = %q, want opus", rec2.Model)
	}

	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "worker", Command: []string{"claude", "--model=sonnet"}}); !errors.Is(err, errInvalidRequest) {
		t.Errorf("Dispatch() with --model = %v, want errInvalidRequest", err)
	}

	// Without a model, the command keeps its own.
	rec3, err := srv.Dispatch(ctx, DispatchRequest{Agent: "default", Command: []string{"claude", "--model", "haiku"}})
	if err != nil {
		t.Fatalf("Dispatch() without a model = %v", err)
	}
	if want := []string{"claude", "--model", "haiku", "--dangerously-skip-permissions", "--settings", skipWarning}; !slices.Equal(fr.lastReq.Command, want) {
		t.Errorf("command without a model = %q, want %q", fr.lastReq.Command, want)
	}
	if rec3.Model != "" {
		t.Errorf("record model without a model = %q, want empty", rec3.Model)
	}
}

func TestDispatchMemory(t *testing.T) {
	fr := &fakeRunner{}
	agent := testAgent()
	agent.Memory = "4g"
	srv := newTestServer(t, t.TempDir(), "dev", agent)
	srv.Runner = fr
	if _, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "dev"}); err != nil {
		t.Fatal(err)
	}
	if fr.lastReq.MemoryMiB != 4096 {
		t.Errorf("MemoryMiB = %d, want 4096", fr.lastReq.MemoryMiB)
	}
}

func TestDispatchKeepOpen(t *testing.T) {
	state := t.TempDir()
	fr := &fakeRunner{}
	agent := testAgent()
	agent.CLIs[0].Command = []string{"claude"}
	custom := agent
	custom.KeepOpen = "5m"
	invalid := agent
	invalid.KeepOpen = "soon"
	srv := newTestServer(t, state, "default", agent)
	srv.Config.Agents["invalid"] = invalid
	srv.Config.Agents["custom"] = custom
	srv.Runner = fr
	ctx := context.Background()

	// By default, the run reports when it's finished and is closed 2 minutes later.
	var finishDir string
	fr.run = func(req runner.RunRequest) {
		finishDir = req.FinishDir
		if m, ok := mountAt(req, runner.FinishGuestDir); !ok || m.HostPath != req.FinishDir || m.ReadOnly || m.Relabel != runner.RelabelPrivate {
			t.Errorf("finish mount = %+v (ok=%v), want %q private rw", m, ok, req.FinishDir)
		}
		if st, err := os.Stat(req.FinishDir); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Errorf("finish folder %q: %v", req.FinishDir, err)
		}
	}
	fr.result = runner.RunResult{ExitCode: 1, Closed: true}
	rec, err := srv.Dispatch(ctx, DispatchRequest{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if fr.lastReq.KeepOpen != 2*time.Minute || !strings.HasPrefix(finishDir, filepath.Join(state, "finish")+"/") {
		t.Errorf("request = %+v", fr.lastReq)
	}
	if i := slices.Index(fr.lastReq.Command, "--settings"); i < 0 || !strings.Contains(fr.lastReq.Command[i+1], "/run/hl-agents/finish/finished") {
		t.Errorf("command = %q, want finish hooks", fr.lastReq.Command)
	}
	// A closed session is a run that finished its work.
	if rec.Status != "succeeded" || rec.ExitCode != 0 || rec.Error != "" {
		t.Errorf("closed run recorded as %+v", rec)
	}
	if _, err := os.Stat(finishDir); !os.IsNotExist(err) {
		t.Errorf("finish folder kept after the run: %v", err)
	}

	fr.run = nil
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "custom"}); err != nil {
		t.Fatal(err)
	}
	if fr.lastReq.KeepOpen != 5*time.Minute || fr.lastReq.FinishDir == "" {
		t.Errorf("request = %+v", fr.lastReq)
	}
	if _, ok := mountAt(fr.lastReq, runner.FinishGuestDir); !ok {
		t.Errorf("custom keepOpen missing finish mount: %+v", fr.lastReq.Mounts)
	}

	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "invalid"}); !errors.Is(err, errInvalidRequest) {
		t.Errorf("Dispatch with an invalid keepOpen = %v, want errInvalidRequest", err)
	}
}

func TestInvalidSettingRefusesRun(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*fleet.Agent)
		// command overrides the agent's own.
		command []string
		want    string
	}{
		"questionIdentity": {
			edit: func(a *fleet.Agent) { a.QuestionIdentity = "asker" },
			want: "questionIdentity needs a githubIssues reconciler",
		},
		"unused clis entry": {
			edit: func(a *fleet.Agent) {
				a.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 60}
				a.CLIs = append(a.CLIs, fleet.CLI{Image: "ghcr.io/example/agy", CLI: "agy", Command: []string{"agy", "-i"}})
			},
			want: "clis[1]: ",
		},
		"overridden command": {
			edit: func(a *fleet.Agent) {
				a.CLIs[0].Model = "opus"
				a.CLIs[0].Command = []string{"claude", "--model=sonnet"}
			},
			command: []string{"claude", "-p", "hi"},
			want:    "clis[0]: ",
		},
		"reconciler": {
			edit: func(a *fleet.Agent) { a.Reconciler = &fleet.Reconciler{} },
			want: "reconciler must set one of",
		},
		"prompt": {
			edit: func(a *fleet.Agent) { a.Prompt = "{{" },
			want: "invalid prompt template",
		},
		"rateLimits": {
			edit: func(a *fleet.Agent) { a.RateLimits = []fleet.RateLimit{{Limit: 10, Per: "1d"}} },
			want: `rateLimits[0]: per "1d" `,
		},
		"maxPercent": {
			edit: func(a *fleet.Agent) {
				a.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 500}
			},
			want: "clis[0]: usageLimit.maxPercent 500 ",
		},
		"transcriptPath": {
			edit: func(a *fleet.Agent) { a.CLIs[0].TranscriptPath = "rel" },
			want: "clis[0]: transcriptPath ",
		},
		"reconciler without prompt": {
			edit: func(a *fleet.Agent) {
				a.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
			},
			want: "reconciler needs a prompt",
		},
		"the fleet's observerIdentity": {
			edit: func(a *fleet.Agent) { a.STSIdentity = "reader" },
			want: "must differ from the fleet's sources.github.observerIdentity",
		},
	} {
		t.Run(name, func(t *testing.T) {
			agent := testAgent()
			tc.edit(&agent)
			srv := newTestServer(t, t.TempDir(), "worker", agent)
			srv.Config.Sources = &fleet.Sources{GitHub: &fleet.GitHubSource{ObserverIdentity: "reader"}}
			srv.Runner = &fakeRunner{run: func(runner.RunRequest) { t.Error("a run started, want none") }}
			body, err := json.Marshal(DispatchRequest{Agent: "worker", Command: tc.command})
			if err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			srv.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
			got := w.Body.String()
			if w.Code != http.StatusBadRequest || !strings.Contains(got, tc.want) || strings.Count(got, `agent "worker"`) != 1 {
				t.Errorf("POST /runs = %d %s, want 400 with %q that names the agent once", w.Code, got, tc.want)
			}
			if got := runsCounted(srv, "worker"); got != 0 {
				t.Errorf("counted %d runs, want none", got)
			}
		})
	}
}

func TestIdentityClashRefusesRunsOfBothAgents(t *testing.T) {
	fixer := testAgent()
	fixer.STSIdentity = "agents"
	reviewer := testAgent()
	reviewer.ChecksIdentity = "agents"
	reviewer.Reconciler = &fleet.Reconciler{GitHubReviews: &fleet.GitHubReviewsReconciler{}}
	reviewer.Prompt = "Review it"
	srv := newTestServer(t, t.TempDir(), "fixer", fixer)
	srv.Runner = &fakeRunner{run: func(runner.RunRequest) { t.Error("a run started, want none") }}
	// As when hl agent apply adds an agent while hl-agentd runs.
	srv.UpdateAgents(t.Context(), map[string]fleet.Agent{"fixer": fixer, "reviewer": reviewer})

	for name, want := range map[string]string{
		"fixer":    `agent "fixer": stsIdentity, whose token the microVM gets, must differ from the checksIdentity of agent "reviewer"`,
		"reviewer": `agent "reviewer": checksIdentity must differ from the stsIdentity of agent "fixer"`,
	} {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(DispatchRequest{Agent: name})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			srv.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
			if got := w.Body.String(); w.Code != http.StatusBadRequest || !strings.Contains(got, want) {
				t.Errorf("POST /runs = %d %s, want 400 with %q", w.Code, got, want)
			}
			if got := runsCounted(srv, name); got != 0 {
				t.Errorf("counted %d runs, want none", got)
			}
		})
	}
}

func TestListAgentsShowsRateLimitUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent := testAgent()
		agent.RateLimits = []fleet.RateLimit{{Limit: 3, Per: "1h"}, {Limit: 10, Per: "24h"}}
		srv := newTestServer(t, t.TempDir(), "worker", agent)
		countRuns(t, srv, "worker", 2)
		time.Sleep(time.Hour)
		countRuns(t, srv, "worker", 1)

		w := httptest.NewRecorder()
		srv.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agents", nil))
		var agents map[string]AgentStatus
		if err := json.Unmarshal(w.Body.Bytes(), &agents); err != nil {
			t.Fatal(err)
		}
		want := []RateLimitUse{{RateLimit: agent.RateLimits[0], Used: 1}, {RateLimit: agent.RateLimits[1], Used: 3}}
		if got := agents["worker"].RateLimitUse; !slices.Equal(got, want) {
			t.Errorf("rateLimitUse = %+v, want %+v", got, want)
		}
	})
}

func TestReconcileCheckoutExisting(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	tmp := t.TempDir()
	remoteRoot := filepath.Join(tmp, "remotes")
	origin := filepath.Join(remoteRoot, "pdeslaur", "demo.git")
	if err := os.MkdirAll(filepath.Dir(origin), 0o750); err != nil {
		t.Fatal(err)
	}
	gitRun(tmp, "init", "--bare", origin)
	seed := filepath.Join(tmp, "seed")
	gitRun(tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("default\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(seed, "add", "README.md")
	gitRun(seed, "commit", "-m", "init")
	gitRun(seed, "push", "origin", "HEAD")
	defaultSHA := gitRun(seed, "rev-parse", "HEAD")

	gitRun(seed, "checkout", "-b", "feat/pr-7")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("pr commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(seed, "commit", "-am", "pr commit")
	gitRun(seed, "push", "origin", "feat/pr-7")
	prSHA := gitRun(seed, "rev-parse", "HEAD")

	var gotBranch, gotSHA string
	var ran bool
	fr := &fakeRunner{
		result: runner.RunResult{ExitCode: 0},
		run: func(req runner.RunRequest) {
			ran = true
			gotBranch = gitRun(req.WorkDir, "rev-parse", "--abbrev-ref", "HEAD")
			gotSHA = gitRun(req.WorkDir, "rev-parse", "HEAD")
		},
	}
	fs := &fakeSource{}
	agent := testAgent()
	agent.Repos = []string{"pdeslaur/demo"}
	agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: "agent"}}
	agent.Prompt = "Work on {{.Branch}}"
	srv := newTestServer(t, filepath.Join(tmp, "state"), "worker", agent)
	srv.Runner = fr
	srv.Worktrees = &worktree.Manager{
		Root:    filepath.Join(tmp, "worktrees"),
		BaseURL: "file://" + remoteRoot,
	}
	srv.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) {
		return fs, nil
	}
	ctx := context.Background()

	fs.item = &reconcile.WorkItem{
		Repo:             "pdeslaur/demo",
		Label:            "pr-7",
		Branch:           "feat/pr-7",
		CheckoutExisting: true,
	}
	rec, err := srv.Reconcile(ctx, "worker", false)
	if err != nil {
		t.Fatalf("Reconcile existing branch: %v", err)
	}
	if rec.Status != "succeeded" {
		t.Fatalf("status = %q, err = %q, want succeeded", rec.Status, rec.Error)
	}
	if !ran || gotBranch != "feat/pr-7" || gotSHA != prSHA {
		t.Errorf("ran=%v branch=%q sha=%s, want true feat/pr-7 %s", ran, gotBranch, gotSHA, prSHA)
	}

	ran, gotBranch, gotSHA = false, "", ""
	fs.item = &reconcile.WorkItem{
		Repo:   "pdeslaur/demo",
		Label:  "issue-8",
		Branch: "agent/issue-8",
	}
	rec, err = srv.Reconcile(ctx, "worker", false)
	if err != nil {
		t.Fatalf("Reconcile default branch: %v", err)
	}
	if rec.Status != "succeeded" {
		t.Fatalf("status = %q, err = %q, want succeeded", rec.Status, rec.Error)
	}
	if !ran || gotBranch != "agent/issue-8" || gotSHA != defaultSHA {
		t.Errorf("ran=%v branch=%q sha=%s, want true agent/issue-8 %s", ran, gotBranch, gotSHA, defaultSHA)
	}

	ran = false
	fs.item = &reconcile.WorkItem{
		Repo:             "pdeslaur/demo",
		Label:            "pr-9",
		Branch:           "missing-branch",
		CheckoutExisting: true,
	}
	rec, err = srv.Reconcile(ctx, "worker", false)
	if err != nil {
		t.Fatalf("Reconcile missing branch: %v", err)
	}
	if rec.Status != "failed" || !strings.Contains(rec.Error, "missing-branch") {
		t.Errorf("missing branch record = %+v, want failed mentioning missing-branch", rec)
	}
	if ran {
		t.Error("runner was invoked despite missing remote branch")
	}
}

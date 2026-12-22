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
	"time"

	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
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

// mountAt returns the mount targeting guestPath in req, if any.
func mountAt(req runner.RunRequest, guestPath string) (runner.Mount, bool) {
	for _, m := range req.Mounts {
		if m.GuestPath == guestPath {
			return m, true
		}
	}
	return runner.Mount{}, false
}

// mountsNamed returns all mounts in req with the given name.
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
	dir := t.TempDir()
	qs, err := quota.Open(filepath.Join(dir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
	}

	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			Agents: map[string]fleet.Agent{
				"sweeper": {
					CLIs: []fleet.CLI{{
						Image:   "ghcr.io/pdeslaur/agent-claude:latest",
						Command: []string{"claude"},
					}},
					Repos:    []string{"pdeslaur/homelab"},
					TTL:      "10m",
					DailyCap: 1,
					KeepOpen: true,
				},
			},
		},
		Runner: fr,
		Quotas: qs,
	}
	h := srv.Handler(context.Background())

	// Disallowed repo returns 400.
	body, _ := json.Marshal(DispatchRequest{Agent: "sweeper", Repo: "other/repo"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disallowed repo status = %d, want 400", rec.Code)
	}

	// First valid run succeeds and sets per-agent ProxyURL.
	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-1"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("first run status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if fr.lastReq.ProxyURL != "http://sweeper:x@hl-agents-proxy:3128" {
		t.Errorf("ProxyURL = %q", fr.lastReq.ProxyURL)
	}

	// Second run hits dailyCap=1 and returns 429.
	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-2"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second run status = %d, want 429", rec.Code)
	}

	// GET /runs returns the recorded run.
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
	repo  string
	ident string
}

func (f *fakeMinter) Token(_ context.Context, repo, identity string) (string, error) {
	f.repo = repo
	f.ident = identity
	return f.token, f.err
}

func TestDispatchGitHubAuth(t *testing.T) {
	t.Run("mints token and injects git credential env", func(t *testing.T) {
		dir := t.TempDir()
		fr := &fakeRunner{
			result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
		}
		fm := &fakeMinter{token: "ghs_ephemeral"}
		srv := &Server{
			Config: fleet.Config{
				Host:      "mini01",
				Network:   "hl-agents",
				ProxyPort: 3128,
				WorkDir:   filepath.Join(dir, "work"),
				Agents: map[string]fleet.Agent{
					"claude": {
						CLIs:        []fleet.CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
						Repos:       []string{"pdeslaur/hl-agents"},
						TTL:         "10m",
						DailyCap:    5,
						STSIdentity: "hl-agents",
					},
				},
			},
			Runner:     fr,
			GitHubAuth: fm,
		}

		rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "claude", Label: "run-1"})
		if err != nil {
			t.Fatalf("Dispatch() error = %v", err)
		}
		if rec.Status != "succeeded" {
			t.Fatalf("status = %q, err = %q", rec.Status, rec.Error)
		}
		if fm.repo != "pdeslaur/hl-agents" || fm.ident != "hl-agents" {
			t.Errorf("minter called with repo=%q ident=%q", fm.repo, fm.ident)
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
		dir := t.TempDir()
		srv := &Server{
			Config: fleet.Config{
				WorkDir: filepath.Join(dir, "work"),
				Agents: map[string]fleet.Agent{
					"claude": {
						CLIs:        []fleet.CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
						Repos:       []string{"pdeslaur/hl-agents"},
						STSIdentity: "hl-agents",
					},
				},
			},
			Runner: &fakeRunner{},
		}
		rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "claude", Label: "run-2"})
		if err != nil {
			t.Fatalf("Dispatch() error = %v", err)
		}
		if rec.Status != "failed" || !strings.Contains(rec.Error, "SPIRE GitHub auth is not configured") {
			t.Fatalf("expected missing minter failure, got %+v", rec)
		}
	})

	t.Run("fails when minter returns error", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{
			Config: fleet.Config{
				WorkDir: filepath.Join(dir, "work"),
				Agents: map[string]fleet.Agent{
					"claude": {
						CLIs:        []fleet.CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
						Repos:       []string{"pdeslaur/hl-agents"},
						STSIdentity: "hl-agents",
					},
				},
			},
			Runner:     &fakeRunner{},
			GitHubAuth: &fakeMinter{err: errors.New("octo-sts 403")},
		}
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

func TestReconcileTrigger(t *testing.T) {
	dir := t.TempDir()
	qs, err := quota.Open(filepath.Join(dir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
	}
	fs := &fakeSource{}

	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			Agents: map[string]fleet.Agent{
				"worker": {
					CLIs:          []fleet.CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
					Repos:         []string{"pdeslaur/hl-agents", "pdeslaur/hl"},
					TTL:           "30m",
					DailyCap:      6,
					DailyAttempts: 1,
					STSIdentity:   "hl-agents",
					Trigger:       &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "agent"}},
					Prompt:        "Fix #{{.Issue.Number}} ({{.Issue.Title}}) in {{.Repo}} on {{.Branch}} and open a PR with Closes #{{.Issue.Number}}.",
				},
			},
		},
		Runner:     fr,
		Quotas:     qs,
		GitHubAuth: &fakeMinter{token: "ghs_reconcile"},
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			if tr.GitHubIssues == nil || tr.GitHubIssues.Label != "agent" {
				t.Errorf("unexpected trigger: %+v", tr)
			}
			return fs, nil
		},
	}
	h := srv.Handler(context.Background())

	// No actionable work: returns 204 and consumes 0 quota.
	body, _ := json.Marshal(ReconcileRequest{Agent: "worker"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reconcile", bytes.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("empty reconcile status = %d, want 204", rec.Code)
	}
	if qs.Counts()["worker"] != 0 {
		t.Fatalf("quota used = %d, want 0", qs.Counts()["worker"])
	}

	// Add an actionable WorkItem.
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
	if len(fr.lastReq.Command) != 1 || !strings.Contains(fr.lastReq.Command[0], "Closes #42") {
		t.Errorf("unexpected command: %v", fr.lastReq.Command)
	}
	if fr.lastReq.ExtraEnv["GIT_AUTHOR_NAME"] != "hl-agents[bot]" {
		t.Errorf("GIT_AUTHOR_NAME = %q, want hl-agents[bot]", fr.lastReq.ExtraEnv["GIT_AUTHOR_NAME"])
	}
	if qs.Counts()["worker"] != 1 {
		t.Fatalf("quota used = %d, want 1", qs.Counts()["worker"])
	}

	// The item used its only attempt of the day, so it's passed over.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/reconcile", bytes.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second attempt status = %d, want 204", rec.Code)
	}
	if qs.Counts()["worker"] != 1 {
		t.Fatalf("quota used = %d, want 1", qs.Counts()["worker"])
	}
}

func TestDispatchModel(t *testing.T) {
	fr := &fakeRunner{}
	srv := &Server{
		Config: fleet.Config{
			WorkDir: t.TempDir(),
			Agents: map[string]fleet.Agent{
				"worker": {
					CLIs: []fleet.CLI{{
						Image:   "ghcr.io/pdeslaur/agent-claude:latest",
						Model:   "opus",
						Command: []string{"claude"},
					}},
					Repos:    []string{"o/r"},
					DailyCap: 5,
					Trigger:  &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{}},
					Prompt:   "Fix #{{.Issue.Number}}",
				},
				"default": {
					CLIs: []fleet.CLI{{
						Image:   "ghcr.io/pdeslaur/agent-claude:latest",
						Command: []string{"claude"},
					}},
					DailyCap: 5,
				},
			},
		},
		Runner: fr,
		SourceFor: func(*fleet.Trigger) (reconcile.Source, error) {
			iss := &reconcile.Issue{Number: 7}
			return &fakeSource{item: &reconcile.WorkItem{Repo: "o/r", Label: "issue-7", Issue: iss, Data: iss}}, nil
		},
	}
	ctx := context.Background()

	// A scheduled run adds the model after the prompt.
	rec, err := srv.Reconcile(ctx, "worker", false)
	if err != nil {
		t.Fatalf("Reconcile() = %v", err)
	}
	if want := []string{"claude", "Fix #7", "--model", "opus"}; !slices.Equal(fr.lastReq.Command, want) {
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
	if want := []string{"claude", "-p", "hi", "--model", "opus"}; !slices.Equal(fr.lastReq.Command, want) {
		t.Errorf("manual command = %q, want %q", fr.lastReq.Command, want)
	}
	if rec2.Model != "opus" {
		t.Errorf("manual record model = %q, want opus", rec2.Model)
	}

	// Its own command can't choose another model.
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "worker", Command: []string{"claude", "--model=sonnet"}}); !errors.Is(err, errInvalidRequest) {
		t.Errorf("Dispatch() with --model = %v, want errInvalidRequest", err)
	}

	// Without a model, the command is left as it is.
	rec3, err := srv.Dispatch(ctx, DispatchRequest{Agent: "default", Command: []string{"claude", "--model", "haiku"}})
	if err != nil {
		t.Fatalf("Dispatch() without a model = %v", err)
	}
	if want := []string{"claude", "--model", "haiku"}; !slices.Equal(fr.lastReq.Command, want) {
		t.Errorf("command without a model = %q, want %q", fr.lastReq.Command, want)
	}
	if rec3.Model != "" {
		t.Errorf("record model without a model = %q, want empty", rec3.Model)
	}
}

func TestDispatchMemory(t *testing.T) {
	fr := &fakeRunner{}
	srv := &Server{
		Config: fleet.Config{
			WorkDir: t.TempDir(),
			Agents:  map[string]fleet.Agent{"dev": {CLIs: []fleet.CLI{{Image: "img"}}, DailyCap: 10, Memory: "4g"}},
		},
		Runner: fr,
	}
	if _, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "dev"}); err != nil {
		t.Fatal(err)
	}
	if fr.lastReq.MemoryMiB != 4096 {
		t.Errorf("MemoryMiB = %d, want 4096", fr.lastReq.MemoryMiB)
	}
}

func TestDispatchCloseAfter(t *testing.T) {
	state := t.TempDir()
	fr := &fakeRunner{}
	agent := fleet.Agent{CLIs: []fleet.CLI{{Image: "img", Command: []string{"claude"}}}, DailyCap: 10}
	off := agent
	off.CloseAfter = "off"
	custom := agent
	custom.CloseAfter = "5m"
	srv := &Server{
		Config: fleet.Config{
			StateDir: state,
			WorkDir:  t.TempDir(),
			Agents:   map[string]fleet.Agent{"default": agent, "off": off, "custom": custom},
		},
		Runner: fr,
	}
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
	if fr.lastReq.CloseAfter != 2*time.Minute || !strings.HasPrefix(finishDir, filepath.Join(state, "finish")+"/") {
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

	// An agent's own wait.
	fr.run = nil
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "custom"}); err != nil {
		t.Fatal(err)
	}
	if fr.lastReq.CloseAfter != 5*time.Minute || fr.lastReq.FinishDir == "" {
		t.Errorf("request = %+v", fr.lastReq)
	}
	if _, ok := mountAt(fr.lastReq, runner.FinishGuestDir); !ok {
		t.Errorf("custom closeAfter missing finish mount: %+v", fr.lastReq.Mounts)
	}

	// Closing turned off: nothing to report to, and the command is left alone.
	fr.result = runner.RunResult{ExitCode: 1}
	rec, err = srv.Dispatch(ctx, DispatchRequest{Agent: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mountAt(fr.lastReq, runner.FinishGuestDir); ok || fr.lastReq.FinishDir != "" || fr.lastReq.CloseAfter != 0 || !slices.Equal(fr.lastReq.Command, []string{"claude"}) {
		t.Errorf("request with closing off = %+v", fr.lastReq)
	}
	if rec.Status != "failed" {
		t.Errorf("run that exited 1 recorded as %+v", rec)
	}
}

func TestCloseAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"":    2 * time.Minute,
		"off": 0,
		"30s": 30 * time.Second,
		"0s":  2 * time.Minute,
		"-1m": 2 * time.Minute,
		"bad": 2 * time.Minute,
	} {
		if got := closeAfter(v); got != want {
			t.Errorf("closeAfter(%q) = %v, want %v", v, got, want)
		}
	}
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
	srv := &Server{
		Config: fleet.Config{
			WorkDir: filepath.Join(tmp, "work"),
			Agents: map[string]fleet.Agent{
				"worker": {
					CLIs:     []fleet.CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
					Repos:    []string{"pdeslaur/demo"},
					TTL:      "10m",
					DailyCap: 10,
					Trigger:  &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "agent"}},
					Prompt:   "Work on {{.Branch}}",
				},
			},
		},
		Runner: fr,
		Worktrees: &worktree.Manager{
			Root:    filepath.Join(tmp, "worktrees"),
			BaseURL: "file://" + remoteRoot,
		},
		SourceFor: func(*fleet.Trigger) (reconcile.Source, error) {
			return fs, nil
		},
	}
	ctx := context.Background()

	// WorkItem with CheckoutExisting checks out the existing remote branch.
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

	// WorkItem without CheckoutExisting keeps the fresh agent/<label> branch from default.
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

	// Missing remote branch fails run setup without invoking the runner.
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

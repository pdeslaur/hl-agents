package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/findings"
	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type fakeFindingsAPI struct {
	mu          sync.Mutex
	nextNumber  int
	issues      map[int]*github.Issue
	closed      map[int]bool
	comments    map[int][]string
	tokens      []string
	writeCalls  int
	failCreate  error
	failList    error
	ensuredLbls []string
}

func newFakeFindingsAPI() *fakeFindingsAPI {
	return &fakeFindingsAPI{
		nextNumber: 1,
		issues:     map[int]*github.Issue{},
		closed:     map[int]bool{},
		comments:   map[int][]string{},
	}
}

func (f *fakeFindingsAPI) seed(iss github.Issue) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if iss.Number == 0 {
		iss.Number = f.nextNumber
	}
	if iss.Number >= f.nextNumber {
		f.nextNumber = iss.Number + 1
	}
	if iss.HTMLURL == "" {
		iss.HTMLURL = fmt.Sprintf("https://github.com/example/app/issues/%d", iss.Number)
	}
	cp := iss
	cp.Labels = slices.Clone(iss.Labels)
	f.issues[cp.Number] = &cp
	return cp.Number
}

func (f *fakeFindingsAPI) ListOpenIssues(_ context.Context, token, _ string, label string) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	if f.failList != nil {
		return nil, f.failList
	}
	var out []github.Issue
	for num := 1; num < f.nextNumber; num++ {
		iss, ok := f.issues[num]
		if !ok || f.closed[num] {
			continue
		}
		if label != "" {
			matched := false
			for _, l := range iss.Labels {
				if strings.EqualFold(l, label) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		cp := *iss
		cp.Labels = slices.Clone(iss.Labels)
		out = append(out, cp)
	}
	return out, nil
}

func (f *fakeFindingsAPI) EnsureLabel(_ context.Context, token, _ string, name, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.writeCalls++
	f.ensuredLbls = append(f.ensuredLbls, name)
	return nil
}

func (f *fakeFindingsAPI) CreateIssue(_ context.Context, token, repo, title, body string, labels []string) (github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.writeCalls++
	if f.failCreate != nil {
		return github.Issue{}, f.failCreate
	}
	num := f.nextNumber
	f.nextNumber++
	iss := github.Issue{
		Number:  num,
		Title:   title,
		Body:    body,
		HTMLURL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, num),
		Labels:  slices.Clone(labels),
	}
	f.issues[num] = &iss
	return iss, nil
}

func (f *fakeFindingsAPI) UpdateIssue(_ context.Context, token, _ string, number int, title, body string, labels []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.writeCalls++
	iss, ok := f.issues[number]
	if !ok {
		return github.ErrNotFound
	}
	iss.Title = title
	iss.Body = body
	iss.Labels = slices.Clone(labels)
	return nil
}

func (f *fakeFindingsAPI) CreateComment(_ context.Context, token, _ string, number int, body string) (github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.writeCalls++
	f.comments[number] = append(f.comments[number], body)
	return github.Comment{Body: body}, nil
}

func (f *fakeFindingsAPI) CloseIssue(_ context.Context, token, _ string, number int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.writeCalls++
	f.closed[number] = true
	return nil
}

func fakeTreeClient(treeJSON string) *http.Client {
	return &http.Client{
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
}

func TestAuditFindingsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	const (
		repo           = "example/app"
		agentName      = "code-audit"
		stsIdentity    = "audit-ro"
		issuesIdentity = "audit-issues"
		auditPath      = "internal/dispatcher"
	)

	api := newFakeFindingsAPI()
	managedLbl := findings.ManagedLabel(agentName, auditPath)

	// Seed two prior open managed issues: one will be resolved, one updated.
	prior1 := findings.Finding{ID: "stale-finding", Title: "Old bug", Body: "Fixed now.", Path: auditPath}
	t1, b1, err := findings.RenderIssue(prior1)
	if err != nil {
		t.Fatal(err)
	}
	num1 := api.seed(github.Issue{Title: t1, Body: b1, Labels: []string{"audit", managedLbl}})

	prior2 := findings.Finding{ID: "keep-finding", Title: "Still present", Body: "Original body.", Path: auditPath}
	t2, b2, err := findings.RenderIssue(prior2)
	if err != nil {
		t.Fatal(err)
	}
	num2 := api.seed(github.Issue{Title: t2, Body: b2, Labels: []string{"audit", "triage", managedLbl}})

	treeJSON := `{
		"sha": "root-1",
		"truncated": false,
		"tree": [
			{"path": "internal/dispatcher", "type": "tree", "sha": "sha-disp-1"}
		]
	}`

	var (
		gotPrompt      string
		gotExtraEnv    map[string]string
		gotFindingsDir string
		gotPriorJSON   []byte
	)

	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 0},
		run: func(req runner.RunRequest) {
			gotPrompt = req.Command[2]
			gotExtraEnv = req.ExtraEnv
			if m, ok := mountAt(req, findings.GuestDir); ok {
				gotFindingsDir = m.HostPath
				gotPriorJSON, _ = os.ReadFile(filepath.Join(m.HostPath, findings.PriorFileName))
				// Agent writes updated + new finding (omitting stale-finding).
				out := `{
					"findings": [
						{"id": "keep-finding", "title": "Still present", "body": "Updated body.", "path": "internal/dispatcher"},
						{"id": "new-finding", "title": "New leak", "body": "Details here.", "path": "internal/dispatcher"}
					]
				}`
				_ = os.WriteFile(filepath.Join(m.HostPath, findings.FileName), []byte(out), 0o644)
			}
		},
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			StateDir:  stateDir,
			Agents: map[string]fleet.Agent{
				agentName: {
					Image:          "ghcr.io/pdeslaur/agent-claude:latest",
					Command:        []string{"claude", "-p"},
					Repos:          []string{repo},
					TTL:            "10m",
					DailyCap:       10,
					DailyAttempts:  2,
					STSIdentity:    stsIdentity,
					IssuesIdentity: issuesIdentity,
					Issues: &fleet.Issues{
						MaxOpenIssues: 5,
						Labels:        []string{"audit"},
					},
					Trigger: &fleet.Trigger{
						GitHubPaths: &fleet.GitHubPathsTrigger{
							Paths: []string{"internal/*"},
						},
					},
					Prompt: "Audit {{.Data.Path}}. Prior:{{range .Data.Prior}} {{.ID}}{{end}}",
				},
			},
		},
		Runner:      fr,
		Quotas:      qs,
		GitHubAuth:  identMinter{},
		FindingsAPI: api,
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			return &reconcile.GitHubPathsSource{
				Paths: tr.GitHubPaths.Paths,
				Poller: &reconcile.GitHubPoller{
					Client: &github.Client{
						APIURL:     "https://api.github.example",
						HTTPClient: fakeTreeClient(treeJSON),
					},
				},
			}, nil
		},
		now: func() time.Time { return now },
	}

	rec, err := srv.Reconcile(context.Background(), agentName, false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("Reconcile: rec=%+v err=%v", rec, err)
	}

	// 1. Guest env must NEVER contain the issuesIdentity token.
	if gotExtraEnv["GH_TOKEN"] != "tok-"+stsIdentity {
		t.Fatalf("guest GH_TOKEN = %q, want %q", gotExtraEnv["GH_TOKEN"], "tok-"+stsIdentity)
	}
	for k, v := range gotExtraEnv {
		if strings.Contains(v, issuesIdentity) {
			t.Fatalf("guest env %s leaked issuesIdentity token: %q", k, v)
		}
	}

	// 2. Prior findings reached both the prompt (.Data.Prior) and prior.json.
	if gotPrompt != "Audit internal/dispatcher. Prior: stale-finding keep-finding" {
		t.Fatalf("prompt = %q", gotPrompt)
	}
	var priorDoc struct {
		Findings []findings.Finding `json:"findings"`
	}
	if err := json.Unmarshal(gotPriorJSON, &priorDoc); err != nil {
		t.Fatalf("unmarshal prior.json (%q): %v", string(gotPriorJSON), err)
	}
	if len(priorDoc.Findings) != 2 || priorDoc.Findings[0].ID != "stale-finding" || priorDoc.Findings[1].ID != "keep-finding" {
		t.Fatalf("prior.json findings = %+v", priorDoc.Findings)
	}

	// 3. Findings folder was cleaned up after run.
	if gotFindingsDir == "" {
		t.Fatal("expected FindingsDir to be set")
	}
	if _, err := os.Stat(gotFindingsDir); !os.IsNotExist(err) {
		t.Fatalf("expected findings folder %s to be removed, stat err = %v", gotFindingsDir, err)
	}

	// 4. All FindingsAPI calls used the host-only issuesIdentity token.
	if len(api.tokens) == 0 {
		t.Fatal("expected FindingsAPI calls")
	}
	for _, tok := range api.tokens {
		if tok != "tok-"+issuesIdentity {
			t.Fatalf("FindingsAPI called with token %q, want %q", tok, "tok-"+issuesIdentity)
		}
	}

	// 5. GitHub issues match findings.json: num1 closed, num2 updated (preserving triage label), num3 created with only configured labels + managed label.
	if !api.closed[num1] {
		t.Errorf("expected stale finding #%d to be closed", num1)
	}
	if api.closed[num2] {
		t.Errorf("expected keep-finding #%d to remain open", num2)
	}
	if !strings.Contains(api.issues[num2].Body, "Updated body.") {
		t.Errorf("expected #%d body updated, got %q", num2, api.issues[num2].Body)
	}
	if !slices.Contains(api.issues[num2].Labels, "triage") {
		t.Errorf("expected #%d to preserve human label triage, got %v", num2, api.issues[num2].Labels)
	}
	created, ok := api.issues[3]
	if !ok {
		t.Fatalf("expected new issue #3 to be created, issues = %+v", api.issues)
	}
	if created.Title != "New leak" {
		t.Errorf("created title = %q, want %q", created.Title, "New leak")
	}
	wantLabels := []string{"audit", managedLbl}
	if !slices.Equal(created.Labels, wantLabels) {
		t.Errorf("created labels = %v, want %v (no default needs-human)", created.Labels, wantLabels)
	}

	// 6. Tree SHA was recorded after successful reconcile, so next poll skips it.
	st, err := reconcile.OpenPathStore(PathsFile(stateDir, agentName))
	if err != nil {
		t.Fatal(err)
	}
	audit, ok := st.Get(repo, auditPath)
	if !ok || audit.TreeSHA != "sha-disp-1" {
		t.Fatalf("path audit = %+v, ok=%v, want sha-disp-1", audit, ok)
	}
	rec, err = srv.Reconcile(context.Background(), agentName, false)
	if err != nil || rec != nil {
		t.Fatalf("second poll should skip unchanged path: rec=%+v err=%v", rec, err)
	}
}

func TestAuditFindingsNotRecordedWhenReconcileFails(t *testing.T) {
	for name, tc := range map[string]struct {
		write      func(dir string)
		failCreate error
		exitCode   int
		wantWrites int
	}{
		"reconcile api error": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, findings.FileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"B"}]}`), 0o644)
			},
			failCreate: errors.New("github 502"),
			wantWrites: 2, // EnsureLabel + failed CreateIssue
		},
		"invalid findings json": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, findings.FileName), []byte(`{bad json`), 0o644)
			},
			wantWrites: 0,
		},
		"missing findings json": {
			write:      func(string) {},
			wantWrites: 0,
		},
		"run failed": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, findings.FileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"B"}]}`), 0o644)
			},
			exitCode:   1,
			wantWrites: 0,
		},
		"leaked guest token": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, findings.FileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"leak tok-audit-ro"}]}`), 0o644)
			},
			wantWrites: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stateDir := filepath.Join(dir, "state")
			qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
			if err != nil {
				t.Fatal(err)
			}

			api := newFakeFindingsAPI()
			api.failCreate = tc.failCreate
			treeJSON := `{"sha":"root-1","truncated":false,"tree":[{"path":"internal/a","type":"tree","sha":"sha-a"}]}`

			fr := &fakeRunner{
				result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: tc.exitCode},
				run: func(req runner.RunRequest) {
					if m, ok := mountAt(req, findings.GuestDir); ok {
						tc.write(m.HostPath)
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
						"auditor": {
							Image:          "ghcr.io/pdeslaur/agent-claude:latest",
							Command:        []string{"claude", "-p"},
							Repos:          []string{"example/app"},
							TTL:            "10m",
							DailyCap:       10,
							DailyAttempts:  2,
							STSIdentity:    "audit-ro",
							IssuesIdentity: "audit-issues",
							Trigger: &fleet.Trigger{
								GitHubPaths: &fleet.GitHubPathsTrigger{
									Paths: []string{"internal/*"},
								},
							},
							Prompt: "Audit {{.Data.Path}}",
						},
					},
				},
				Runner:      fr,
				Quotas:      qs,
				GitHubAuth:  identMinter{},
				FindingsAPI: api,
				SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
					return &reconcile.GitHubPathsSource{
						Paths: tr.GitHubPaths.Paths,
						Poller: &reconcile.GitHubPoller{
							Client: &github.Client{
								APIURL:     "https://api.github.example",
								HTTPClient: fakeTreeClient(treeJSON),
							},
						},
					}, nil
				},
			}

			rec, err := srv.Reconcile(context.Background(), "auditor", false)
			if err != nil || rec == nil {
				t.Fatalf("Reconcile: rec=%+v err=%v", rec, err)
			}
			if api.writeCalls != tc.wantWrites {
				t.Errorf("writeCalls = %d, want %d", api.writeCalls, tc.wantWrites)
			}
			st, err := reconcile.OpenPathStore(PathsFile(stateDir, "auditor"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := st.Get("example/app", "internal/a"); ok {
				t.Fatal("tree SHA should not have been recorded")
			}
		})
	}
}

func TestAuditFindingsWithoutSTSIdentity(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	api := newFakeFindingsAPI()
	treeJSON := `{"sha":"root-1","truncated":false,"tree":[{"path":"internal/a","type":"tree","sha":"sha-a"}]}`

	var gotExtraEnv map[string]string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 0},
		run: func(req runner.RunRequest) {
			gotExtraEnv = req.ExtraEnv
			if m, ok := mountAt(req, findings.GuestDir); ok {
				_ = os.WriteFile(filepath.Join(m.HostPath, findings.FileName), []byte(`{"findings":[]}`), 0o644)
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
				"auditor": {
					Image:          "ghcr.io/pdeslaur/agent-claude:latest",
					Command:        []string{"claude", "-p"},
					Repos:          []string{"example/app"},
					TTL:            "10m",
					DailyCap:       10,
					IssuesIdentity: "audit-issues",
					Trigger: &fleet.Trigger{
						GitHubPaths: &fleet.GitHubPathsTrigger{
							Paths: []string{"internal/*"},
						},
					},
					Prompt: "Audit {{.Data.Path}}",
				},
			},
		},
		Runner:      fr,
		Quotas:      qs,
		GitHubAuth:  identMinter{},
		FindingsAPI: api,
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			return &reconcile.GitHubPathsSource{
				Paths: tr.GitHubPaths.Paths,
				Poller: &reconcile.GitHubPoller{
					Client: &github.Client{
						APIURL:     "https://api.github.example",
						HTTPClient: fakeTreeClient(treeJSON),
					},
				},
			}, nil
		},
	}

	rec, err := srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("Reconcile: rec=%+v err=%v", rec, err)
	}
	if len(gotExtraEnv) != 1 || gotExtraEnv[findings.EnvVar] != findings.GuestFile {
		t.Fatalf("expected only %s in guest ExtraEnv when stsIdentity is unset, got %v", findings.EnvVar, gotExtraEnv)
	}
	st, err := reconcile.OpenPathStore(PathsFile(stateDir, "auditor"))
	if err != nil {
		t.Fatal(err)
	}
	if audit, ok := st.Get("example/app", "internal/a"); !ok || audit.TreeSHA != "sha-a" {
		t.Fatalf("expected tree SHA recorded after empty findings reconcile, got %+v ok=%v", audit, ok)
	}
}

package dispatcher

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestAuditFindingsEndToEnd(t *testing.T) {
	stateDir := t.TempDir()

	const (
		repo           = "example/app"
		agentName      = "code-audit"
		stsIdentity    = "audit-ro"
		issuesIdentity = "audit-issues"
		auditPath      = "internal/dispatcher"
	)

	gh := githubtest.New(t, repo, "")
	gh.Push("commit-1", githubtest.TreeEntry{Path: auditPath, Type: "tree", SHA: "sha-disp-1"})
	managedLbl := githubpaths.ManagedLabel(agentName, auditPath)

	// Seed two prior open managed issues: one will be resolved, one updated.
	prior1 := githubpaths.Finding{ID: "stale-finding", Title: "Old bug", Body: "Fixed now.", Path: auditPath}
	t1, b1, err := githubpaths.RenderIssue(prior1)
	if err != nil {
		t.Fatal(err)
	}

	prior2 := githubpaths.Finding{ID: "keep-finding", Title: "Still present", Body: "Original body.", Path: auditPath}
	t2, b2, err := githubpaths.RenderIssue(prior2)
	if err != nil {
		t.Fatal(err)
	}
	// GitHub lists the newest issue first.
	num2 := gh.AddIssue(githubtest.Issue{Title: t2, Body: b2, Labels: []string{"audit", "triage", managedLbl}})
	num1 := gh.AddIssue(githubtest.Issue{Title: t1, Body: b1, Labels: []string{"audit", managedLbl}})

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
			if m, ok := mountAt(req, githubpaths.FindingsGuestDir); ok {
				gotFindingsDir = m.HostPath
				gotPriorJSON, _ = os.ReadFile(filepath.Join(m.HostPath, githubpaths.PriorFindingsFileName))
				// Agent writes updated + new finding (omitting stale-finding).
				out := `{
					"findings": [
						{"id": "keep-finding", "title": "Still present", "body": "Updated body.", "path": "internal/dispatcher"},
						{"id": "new-finding", "title": "New leak", "body": "Details here.", "path": "internal/dispatcher"}
					]
				}`
				_ = os.WriteFile(filepath.Join(m.HostPath, githubpaths.FindingsFileName), []byte(out), 0o644)
			}
		},
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	agent := testAgent()
	agent.Repos = []string{repo}
	agent.DailyAttempts = 2
	agent.STSIdentity = stsIdentity
	agent.IssuesIdentity = issuesIdentity
	agent.Issues = &fleet.Issues{MaxOpenIssues: 5, Labels: []string{"audit"}}
	agent.Trigger = &fleet.Trigger{GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}}}
	agent.Prompt = "Audit {{.Data.Path}}. Prior:{{range .Data.Prior}} {{.ID}}{{end}}"
	srv := newTestServer(t, stateDir, agentName, agent)
	srv.Runner = fr
	srv.GitHubAuth = identMinter{}
	useGitHub(srv, gh)
	srv.now = func() time.Time { return now }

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
		Findings []githubpaths.Finding `json:"findings"`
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

	// 4. All requests for issues used the host-only issuesIdentity token.
	issueRequests := slices.DeleteFunc(gh.Requests(), func(r githubtest.Request) bool {
		return !strings.Contains(r.Path, "/issues") && !strings.Contains(r.Path, "/labels")
	})
	if len(issueRequests) == 0 {
		t.Fatal("expected requests for issues")
	}
	for _, r := range issueRequests {
		if r.Token != "tok-"+issuesIdentity {
			t.Fatalf("%s %s used token %q, want %q", r.Method, r.Path, r.Token, "tok-"+issuesIdentity)
		}
	}

	// 5. GitHub issues match findings.json: num1 closed, num2 updated (preserving triage label), num3 created with only configured labels + managed label.
	if got := gh.Issue(num1).State; got != "closed" {
		t.Errorf("stale finding #%d is %s, want closed", num1, got)
	}
	kept := gh.Issue(num2)
	if kept.State != "open" {
		t.Errorf("keep-finding #%d is %s, want open", num2, kept.State)
	}
	if !strings.Contains(kept.Body, "Updated body.") {
		t.Errorf("expected #%d body updated, got %q", num2, kept.Body)
	}
	if !slices.Contains(kept.Labels, "triage") {
		t.Errorf("expected #%d to preserve human label triage, got %v", num2, kept.Labels)
	}
	created := gh.Issue(3)
	if created.Title != "New leak" {
		t.Errorf("created title = %q, want %q", created.Title, "New leak")
	}
	wantLabels := []string{"audit", managedLbl}
	if !slices.Equal(created.Labels, wantLabels) {
		t.Errorf("created labels = %v, want %v (no default needs-human)", created.Labels, wantLabels)
	}

	// 6. Tree SHA was recorded after successful reconcile, so next poll skips it.
	st, err := githubpaths.OpenStore(githubpaths.PathsFile(stateDir, agentName))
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
		failCreate bool
		exitCode   int
		wantWrites int
	}{
		"reconcile api error": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, githubpaths.FindingsFileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"B"}]}`), 0o644)
			},
			failCreate: true,
			wantWrites: 2, // the managed label + the failed issue
		},
		"invalid findings json": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, githubpaths.FindingsFileName), []byte(`{bad json`), 0o644)
			},
			wantWrites: 0,
		},
		"missing findings json": {
			write:      func(string) {},
			wantWrites: 0,
		},
		"run failed": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, githubpaths.FindingsFileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"B"}]}`), 0o644)
			},
			exitCode:   1,
			wantWrites: 0,
		},
		"leaked guest token": {
			write: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, githubpaths.FindingsFileName),
					[]byte(`{"findings":[{"id":"a","title":"A","body":"leak tok-audit-ro"}]}`), 0o644)
			},
			wantWrites: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()

			gh := githubtest.New(t, "example/app", "")
			if tc.failCreate {
				gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: "/repos/example/app/issues", Times: 1})
			}
			gh.Push("commit-1", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"})

			fr := &fakeRunner{
				result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: tc.exitCode},
				run: func(req runner.RunRequest) {
					if m, ok := mountAt(req, githubpaths.FindingsGuestDir); ok {
						tc.write(m.HostPath)
					}
				},
			}

			agent := testAgent()
			agent.DailyAttempts = 2
			agent.STSIdentity = "audit-ro"
			agent.IssuesIdentity = "audit-issues"
			agent.Trigger = &fleet.Trigger{GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}}}
			agent.Prompt = "Audit {{.Data.Path}}"
			srv := newTestServer(t, stateDir, "auditor", agent)
			srv.Runner = fr
			srv.GitHubAuth = identMinter{}
			useGitHub(srv, gh)

			rec, err := srv.Reconcile(context.Background(), "auditor", false)
			if err != nil || rec == nil {
				t.Fatalf("Reconcile: rec=%+v err=%v", rec, err)
			}
			if got := gh.Writes(); len(got) != tc.wantWrites {
				t.Errorf("writes = %+v, want %d", got, tc.wantWrites)
			}
			st, err := githubpaths.OpenStore(githubpaths.PathsFile(stateDir, "auditor"))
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
	stateDir := t.TempDir()

	gh := githubtest.New(t, "example/app", "")
	gh.Push("commit-1", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-a"})

	var gotExtraEnv map[string]string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 0},
		run: func(req runner.RunRequest) {
			gotExtraEnv = req.ExtraEnv
			if m, ok := mountAt(req, githubpaths.FindingsGuestDir); ok {
				_ = os.WriteFile(filepath.Join(m.HostPath, githubpaths.FindingsFileName), []byte(`{"findings":[]}`), 0o644)
			}
		},
	}

	agent := testAgent()
	agent.STSIdentity = ""
	agent.IssuesIdentity = "audit-issues"
	agent.Trigger = &fleet.Trigger{GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}}}
	agent.Prompt = "Audit {{.Data.Path}}"
	srv := newTestServer(t, stateDir, "auditor", agent)
	srv.Runner = fr
	srv.GitHubAuth = identMinter{}
	useGitHub(srv, gh)

	rec, err := srv.Reconcile(context.Background(), "auditor", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("Reconcile: rec=%+v err=%v", rec, err)
	}
	if len(gotExtraEnv) != 1 || gotExtraEnv[githubpaths.FindingsEnvVar] != githubpaths.FindingsGuestFile {
		t.Fatalf("expected only %s in guest ExtraEnv when stsIdentity is unset, got %v", githubpaths.FindingsEnvVar, gotExtraEnv)
	}
	st, err := githubpaths.OpenStore(githubpaths.PathsFile(stateDir, "auditor"))
	if err != nil {
		t.Fatal(err)
	}
	if audit, ok := st.Get("example/app", "internal/a"); !ok || audit.TreeSHA != "sha-a" {
		t.Fatalf("expected tree SHA recorded after empty findings reconcile, got %+v ok=%v", audit, ok)
	}
}

package dispatcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestReconcileGitHubPRsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}

	ciStatus := "in_progress"
	ciConclusion := ""
	ghClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/pdeslaur/hl-agents/pulls":
				_, _ = rec.WriteString(`[{
					"number": 107,
					"title": "Add githubPRs trigger",
					"html_url": "https://github.com/pdeslaur/hl-agents/pull/107",
					"head": {"ref": "agent/issue-107", "sha": "deadbeef", "repo": {"full_name": "pdeslaur/hl-agents"}},
					"base": {"ref": "main", "repo": {"full_name": "pdeslaur/hl-agents"}}
				}]`)
			case "/repos/pdeslaur/hl-agents/pulls/107":
				_, _ = rec.WriteString(`{
					"mergeable": true,
					"mergeable_state": "unstable",
					"head": {"ref": "agent/issue-107", "sha": "deadbeef", "repo": {"full_name": "pdeslaur/hl-agents"}},
					"base": {"ref": "main", "repo": {"full_name": "pdeslaur/hl-agents"}}
				}`)
			case "/repos/pdeslaur/hl-agents/pulls/107/commits":
				_, _ = rec.WriteString(`[{"parents": [{"sha": "p1"}]}]`)
			case "/repos/pdeslaur/hl-agents/commits/deadbeef/check-runs":
				_, _ = rec.WriteString(`{"check_runs": [{
					"name": "test",
					"status": "` + ciStatus + `",
					"conclusion": "` + ciConclusion + `",
					"output": {"title": "Test failed", "summary": "boom"}
				}]}`)
			case "/graphql":
				_, _ = rec.WriteString(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[]}}}}}`)
			default:
				http.NotFound(rec, r)
			}
			return rec.Result(), nil
		}),
	}

	var prompts []string
	var labels []string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1", ExitCode: 0},
		run: func(req runner.RunRequest) {
			prompts = append(prompts, req.Command[2])
			labels = append(labels, req.Label)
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
				"pr-fixer": {
					CLIs: []fleet.CLI{{
						Image:   "ghcr.io/pdeslaur/agent-claude:latest",
						Command: []string{"claude", "-p"},
					}},
					Repos:         []string{"pdeslaur/hl-agents"},
					TTL:           "10m",
					DailyCap:      10,
					DailyAttempts: 1,
					Trigger: &fleet.Trigger{
						GitHubPRs: &fleet.GitHubPRsTrigger{
							BranchPrefix: "agent/",
						},
					},
					Prompt: "Fix PR #{{.PR.Number}} on {{.Branch}}: {{range .Findings}}{{.Kind}} {{.Name}} {{.Summary}}{{end}}",
				},
			},
		},
		Runner: fr,
		Quotas: qs,
		SourceFor: func(tr *fleet.Trigger) (reconcile.Source, error) {
			src, err := reconcile.SourceFor(tr, ghClient)
			if err != nil {
				return nil, err
			}
			src.(*reconcile.GitHubPRsSource).Poller.Client.APIURL = "https://api.github.example"
			return src, nil
		},
		now: func() time.Time { return now },
	}

	// Poll 1: CI is in_progress -> zero microVMs boot.
	rec, err := srv.Reconcile(context.Background(), "pr-fixer", false)
	if err != nil || rec != nil {
		t.Fatalf("poll 1 (pending CI): rec=%+v err=%v, want nil", rec, err)
	}
	if len(prompts) != 0 {
		t.Fatalf("expected 0 runs while CI pending, got %d", len(prompts))
	}

	// Poll 2: CI failed -> boots microVM with label pr-107 and rendered .PR/.Findings.
	ciStatus = "completed"
	ciConclusion = "failure"
	rec, err = srv.Reconcile(context.Background(), "pr-fixer", false)
	if err != nil || rec == nil || rec.Status != "succeeded" {
		t.Fatalf("poll 2 (failed CI): rec=%+v err=%v", rec, err)
	}
	if len(labels) != 1 || labels[0] != "pr-107" {
		t.Fatalf("labels = %v, want [pr-107]", labels)
	}
	if !strings.Contains(prompts[0], "Fix PR #107 on agent/issue-107:") ||
		!strings.Contains(prompts[0], "<untrusted-content>test</untrusted-content>") {
		t.Errorf("unexpected prompt: %q", prompts[0])
	}

	// Poll 3: dailyAttempts=1 for (repo, "pr-107") exhausted -> skipped.
	rec, err = srv.Reconcile(context.Background(), "pr-fixer", false)
	if err != nil || rec != nil {
		t.Fatalf("poll 3 (dailyAttempts exhausted): rec=%+v err=%v, want nil", rec, err)
	}
}

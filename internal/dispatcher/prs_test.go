package dispatcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestReconcileGitHubPRsEndToEnd(t *testing.T) {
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
	agent := testAgent()
	agent.Repos = []string{"pdeslaur/hl-agents"}
	agent.DailyAttempts = 1
	agent.Trigger = &fleet.Trigger{GitHubPRs: &fleet.GitHubPRsTrigger{BranchPrefix: "agent/"}}
	agent.Prompt = "Fix PR #{{.PR.Number}} on {{.Branch}}: {{range .Findings}}{{.Kind}} {{.Name}} {{.Summary}}{{end}}"
	srv := newTestServer(t, t.TempDir(), "pr-fixer", agent)
	srv.Runner = fr
	srv.SourceFor = func(tr *fleet.Trigger) (reconcile.Source, error) {
		src, err := reconcile.SourceFor(tr, ghClient)
		if err != nil {
			return nil, err
		}
		src.(*reconcile.GitHubPRsSource).Poller.Client.APIURL = "https://api.github.example"
		return src, nil
	}
	srv.now = func() time.Time { return now }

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

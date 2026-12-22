package dispatcher

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestReconcileGitHubPRsEndToEnd(t *testing.T) {
	gh := githubtest.New(t, "pdeslaur/hl-agents", "")
	pr := githubtest.Issue{
		Number:         107,
		Title:          "Add githubPRs trigger",
		IsPullRequest:  true,
		Branch:         "agent/issue-107",
		HeadSHA:        "deadbeef",
		Mergeable:      new(true),
		MergeableState: "unstable",
		Commits:        []githubtest.Commit{{Parents: 1}},
		CheckRuns:      []githubtest.CheckRun{{Name: "test", Status: "in_progress", Title: "Test failed", Summary: "boom"}},
	}
	gh.AddIssue(pr)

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
	useGitHub(srv, gh)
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
	pr.CheckRuns[0].Status = "completed"
	pr.CheckRuns[0].Conclusion = "failure"
	gh.AddIssue(pr)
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

package dispatcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestReconcileGitHubBranchEndToEnd(t *testing.T) {
	const prefix = "agent/repair"
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote", "example", "app.git")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, remote, "init", "-q", "-b", "main")
	git(t, remote, "commit", "-q", "--allow-empty", "-m", "first")

	gh := githubtest.New(t, "example/app", "")
	pushBroken := func(commit string) {
		gh.Push(commit)
		gh.SetChecks(commit,
			[]githubtest.CheckSuite{{App: "github-actions", Status: "completed", Conclusion: "failure", CheckRuns: 1}},
			[]githubtest.CheckRun{{Name: "test", Status: "completed", Conclusion: "failure"}})
	}

	var prompts []string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1"},
		run: func(req runner.RunRequest) {
			prompts = append(prompts, req.Command[2])
			out, err := exec.Command("git", "-C", req.WorkDir, "branch", "--show-current").Output()
			branch := strings.TrimSpace(string(out))
			if err != nil || !strings.HasPrefix(branch, prefix) || !strings.HasSuffix(req.Command[2], " on "+branch) {
				t.Errorf("clone is on branch %q, %v, want one that starts with %s, as in the prompt %q", branch, err, prefix, req.Command[2])
			}
		},
	}
	agent := testAgent()
	agent.DailyAttempts = 1
	agent.Reconciler = &fleet.Reconciler{GitHubBranch: &fleet.GitHubBranchReconciler{BranchPrefix: prefix}}
	agent.Prompt = "Fix {{.Data.Branch}} at {{.Data.Commit}} on {{.Branch}}"
	srv := newTestServer(t, filepath.Join(dir, "state"), "fixer", agent)
	srv.Runner = fr
	srv.Worktrees = &worktree.Manager{Root: srv.Config.WorkDir, BaseURL: "file://" + filepath.Join(dir, "remote")}
	srv.now = func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }
	useGitHub(srv, gh)
	sweep := func(what string, wantRun bool) {
		t.Helper()
		rec, err := srv.Reconcile(t.Context(), "fixer", false)
		if err != nil || (rec != nil) != wantRun || rec != nil && rec.Status != "succeeded" {
			t.Fatalf("sweep of %s = %+v, %v, want a run: %t", what, rec, err, wantRun)
		}
	}

	pushBroken("aaaaaaaaaaaaaaaa")
	sweep("a broken commit", true)
	sweep("a commit without attempts left", false)
	pushBroken("bbbbbbbbbbbbbbbb")
	sweep("a newer broken commit", true)
	pushBroken("cccccccccccccccc")
	gh.AddIssue(githubtest.Issue{IsPullRequest: true, Branch: prefix + "-bbbbbbbbbbbb"})
	sweep("a commit with an open fix", false)

	want := []string{
		"Fix main at aaaaaaaaaaaaaaaa on agent/repair-aaaaaaaaaaaa",
		"Fix main at bbbbbbbbbbbbbbbb on agent/repair-bbbbbbbbbbbb",
	}
	if !slices.Equal(prompts, want) {
		t.Errorf("prompts = %q, want %q", prompts, want)
	}
}

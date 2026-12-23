package dispatcher

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubreviews"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const blockingReview = `{"findings": [{"title": "Race", "body": "Lock it.", "path": "a.go", "line": 2, "blocking": true}]}`

// setReviews has agent review pull requests.
func setReviews(agent *fleet.Agent) {
	agent.STSIdentity = "reviewer"
	agent.QuestionIdentity = ""
	agent.ChecksIdentity = "reviewer-checks"
	agent.Trigger = &fleet.Trigger{GitHubReviews: &fleet.GitHubReviewsTrigger{
		BranchPrefix:  "agent/",
		ExcludeLabels: []string{"skip-review"},
	}}
	agent.Prompt = "Review #{{.PR.Number}} at {{.PR.HeadSHA}}"
}

// reviewablePR returns #7 of example/app, which is ready for a review.
func reviewablePR(sha string) githubtest.Issue {
	return githubtest.Issue{
		Number:         7,
		Title:          "Add a cache",
		IsPullRequest:  true,
		Branch:         "agent/issue-7",
		HeadSHA:        sha,
		Mergeable:      new(true),
		MergeableState: "clean",
		Files:          []githubtest.File{{Path: "a.go", Patch: "@@ -1 +1,2 @@\n line\n+added"}},
	}
}

func onlyCheck(t *testing.T, gh *githubtest.GitHub) githubtest.CheckRun {
	t.Helper()
	checks := gh.Issue(7).CheckRuns
	if len(checks) != 1 {
		t.Fatalf("checks = %+v, want one", checks)
	}
	return checks[0]
}

// checkNoToken fails when the microVM of req can read token.
func checkNoToken(t *testing.T, req runner.RunRequest, token string) {
	t.Helper()
	for k, v := range req.ExtraEnv {
		if strings.Contains(v, token) {
			t.Errorf("guest env %s has the token %q", k, token)
		}
	}
	for _, arg := range req.Command {
		if strings.Contains(arg, token) {
			t.Errorf("guest command has the token %q: %q", token, arg)
		}
	}
	roots := []string{req.WorkDir}
	for _, m := range req.Mounts {
		roots = append(roots, m.HostPath)
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			raw, err := os.ReadFile(p)
			if strings.Contains(string(raw), token) {
				t.Errorf("guest file %s has the token %q", p, token)
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
}

func TestReviewEndToEnd(t *testing.T) {
	const checksToken = "tok-reviewer-checks"
	gh := githubtest.New(t, "example/app", "")
	gh.AddIssue(reviewablePR("commit-1"))

	review := blockingReview
	var prompts []string
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "s1", BlockID: "b1"},
		run: func(req runner.RunRequest) {
			prompts = append(prompts, req.Command[2])
			if check := onlyCheck(t, gh); check.Name != "hl-agents/reviewer" || check.Status != "in_progress" {
				t.Errorf("check during the run = %+v, want hl-agents/reviewer in progress", check)
			}
			if got := req.ExtraEnv["GH_TOKEN"]; got != "tok-reviewer" {
				t.Errorf("guest GH_TOKEN = %q, want tok-reviewer", got)
			}
			checkNoToken(t, req, checksToken)
			m, ok := mountAt(req, reportreview.GuestDir)
			if !ok {
				t.Fatalf("mounts = %+v, want the review folder", req.Mounts)
			}
			i := slices.IndexFunc(req.Command, isMCPConfig)
			if i < 0 || !strings.Contains(req.Command[i], `["mcp","report_review"]`) {
				t.Errorf("command = %q, want an MCP config with only report_review", req.Command)
			}
			if err := os.WriteFile(filepath.Join(m.HostPath, reportreview.FileName), []byte(review), 0o644); err != nil {
				t.Error(err)
			}
		},
	}
	agent := testAgent()
	setReviews(&agent)
	srv := newTestServer(t, t.TempDir(), "reviewer", agent)
	srv.Runner = fr
	srv.GitHubAuth = identMinter{}
	srv.ToolBinary = filepath.Join(t.TempDir(), "hl-agentd")
	if err := os.WriteFile(srv.ToolBinary, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	useGitHub(srv, gh)
	sweep := func() *RunRecord {
		t.Helper()
		rec, err := srv.Reconcile(t.Context(), "reviewer", false)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	if rec := sweep(); rec == nil || rec.Status != "succeeded" {
		t.Fatalf("first sweep = %+v, want a run that succeeded", rec)
	}
	if check := onlyCheck(t, gh); check.Conclusion != "failure" || !strings.Contains(check.Text, "Race") || check.Annotations != 1 {
		t.Errorf("check = %+v, want failure with the finding and its annotation", check)
	}
	for _, w := range gh.Writes() {
		if w.Token != checksToken {
			t.Errorf("%s %s used token %q, want %q", w.Method, w.Path, w.Token, checksToken)
		}
	}
	if rec := sweep(); rec != nil {
		t.Errorf("sweep of a reviewed commit = %+v, want no run", rec)
	}

	excluded := reviewablePR("commit-2")
	excluded.Labels = []string{"skip-review"}
	gh.AddIssue(excluded)
	if rec := sweep(); rec != nil {
		t.Errorf("sweep of an excluded pull request = %+v, want no run", rec)
	}
	if check := onlyCheck(t, gh); check.Conclusion != "skipped" {
		t.Errorf("check of an excluded pull request = %+v, want skipped", check)
	}

	review = `{"findings": []}`
	gh.AddIssue(reviewablePR("commit-2"))
	if rec := sweep(); rec == nil || rec.Status != "succeeded" {
		t.Fatalf("sweep of a new commit = %+v, want a run that succeeded", rec)
	}
	if check := onlyCheck(t, gh); check.Conclusion != "success" {
		t.Errorf("check = %+v, want success", check)
	}
	if got, want := strings.Join(prompts, "\n"), "Review #7 at commit-1\nReview #7 at commit-2"; got != want {
		t.Errorf("prompts = %q, want %q", got, want)
	}
	if left, err := os.ReadDir(githubreviews.ReviewsRoot(srv.Config.StateDir)); err != nil || len(left) != 0 {
		t.Errorf("review folders = %v, %v, want none", left, err)
	}
}

func TestReviewWithoutGitHubAuth(t *testing.T) {
	agent := testAgent()
	setReviews(&agent)
	srv := newTestServer(t, t.TempDir(), "reviewer", agent)
	if _, err := srv.Reconcile(t.Context(), "reviewer", false); err == nil || !strings.Contains(err.Error(), "GitHub auth is not configured") {
		t.Errorf("Reconcile() err = %v, want one about GitHub auth", err)
	}
}

func TestReviewNeedsToolBinary(t *testing.T) {
	gh := githubtest.New(t, "example/app", "")
	gh.AddIssue(reviewablePR("commit-1"))
	agent := testAgent()
	setReviews(&agent)
	srv := newTestServer(t, t.TempDir(), "reviewer", agent)
	srv.Runner = &fakeRunner{run: func(runner.RunRequest) { t.Error("a run started, want none") }}
	srv.GitHubAuth = identMinter{}
	useGitHub(srv, gh)

	rec, err := srv.Reconcile(t.Context(), "reviewer", false)
	if rec != nil || err == nil || !strings.Contains(err.Error(), "can't find its own binary") {
		t.Errorf("Reconcile() = %+v, %v, want an error about the binary", rec, err)
	}
	if checks := gh.Issue(7).CheckRuns; len(checks) != 0 {
		t.Errorf("checks = %+v, want none", checks)
	}
}

func TestReviewAfterRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		noAgents   bool
		conclusion string
		text       string
	}{
		"picked up":     {false, "failure", "1 blocking finding"},
		"agent is gone": {true, "neutral", "interrupted"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRestartFixture(t)
				f.change = setReviews
				git(t, filepath.Join(f.dir, "remote", "example", "app.git"), "branch", "agent/issue-7")
				f.gh.AddIssue(reviewablePR("commit-1"))
				s, ctx, stop := f.start()
				if rec, err := s.Reconcile(ctx, "claude", true); err != nil || rec == nil {
					t.Fatalf("Reconcile() = %+v, %v, want a run", rec, err)
				}
				synctest.Wait()
				stop()
				waitEnded(t, s, "claude")
				if check := onlyCheck(t, f.gh); check.Status != "in_progress" {
					t.Fatalf("check while hl-agentd is stopped = %+v, want it in progress", check)
				}
				// The literal name: a run that started before an upgrade still writes it.
				f.write("reviews", "findings.json", blockingReview)
				f.host.ended["block:session:1"] <- 0

				f.noAgents = tc.noAgents
				s, _, _ = f.start()
				waitEnded(t, s, "claude")
				check := onlyCheck(t, f.gh)
				if check.Status != "completed" || check.Conclusion != tc.conclusion || !strings.Contains(check.Summary, tc.text) {
					t.Errorf("check = %+v, want %s with %q: %s", check, tc.conclusion, tc.text, f.log.String())
				}
				if left, err := os.ReadDir(githubreviews.ReviewsRoot(f.stateDir())); err != nil || len(left) != 0 {
					t.Errorf("review folders = %v, %v, want none", left, err)
				}
			})
		})
	}
}

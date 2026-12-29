package githubreviews

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	guestToken   = "ghs_guestTokenOfTheRun123"
	checksToken  = "token of reviewer-checks"
	checksPath   = "/repos/o/r/check-runs"
	blockingFile = `{"findings": [{"title": "Race", "body": "Lock it.", "path": "a.go", "line": 2, "blocking": true}]}`
	passingFile  = `{"findings": []}`
)

type fakeMinter struct{}

func (fakeMinter) Token(_ context.Context, req githubauth.TokenRequest) (string, error) {
	if req.Agent != "" {
		return "", fmt.Errorf("token of host-only identity %q requested for agent %q", req.Identity, req.Agent)
	}
	return "token of " + req.Identity, nil
}

// newReviews returns Reviews on a GitHub with #7, which is ready for a review.
func newReviews(t *testing.T, checks ...githubtest.CheckRun) (*Reviews, *githubtest.GitHub) {
	t.Helper()
	gh := githubtest.New(t, "o/r", "")
	pr := cleanPR(7, sha1)
	pr.CheckRuns = checks
	pr.Files = []githubtest.File{{Path: "a.go", Patch: "@@ -1 +1,2 @@\n line\n+added"}}
	gh.AddIssue(pr)
	return &Reviews{StateDir: t.TempDir(), Auth: fakeMinter{}, Client: &github.Client{HTTPClient: gh.HTTPClient()}, ToolBinary: "/opt/hl-agentd"}, gh
}

func reviewAgent() fleet.Agent {
	return fleet.Agent{ChecksIdentity: "reviewer-checks", Reconciler: &fleet.Reconciler{GitHubReviews: &fleet.GitHubReviewsReconciler{}}}
}

// nextHooks returns the hooks of the review of #7.
func nextHooks(t *testing.T, rs *Reviews) reconcile.Hooks {
	t.Helper()
	src, err := rs.Source("reviewer", reviewAgent())
	if err != nil {
		t.Fatal(err)
	}
	item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil || item == nil || item.Hooks == nil {
		t.Fatalf("Next() = %+v, %v, want #7 with hooks", item, err)
	}
	return item.Hooks
}

// startReview calls Before, and returns the hooks and the review folder.
func startReview(t *testing.T, rs *Reviews) (hooks reconcile.Hooks, dir string) {
	t.Helper()
	hooks = nextHooks(t, rs)
	extras, err := hooks.Before(t.Context())
	if err != nil {
		t.Fatalf("Before() err = %v", err)
	}
	if len(extras.Folders) != 1 || extras.Folders[0].GuestPath != reportreview.GuestDir || len(extras.Tools) != 1 || extras.Tools[0].Name != reportreview.Name {
		t.Fatalf("Before() = %+v, want the review folder and only %s", extras, reportreview.Name)
	}
	return hooks, extras.Folders[0].HostPath
}

func writeReview(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, reportreview.FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// restart returns the hooks restored from the state of hooks, saved next to a key of the dispatcher.
func restart(t *testing.T, rs *Reviews, hooks reconcile.Hooks) reconcile.Hooks {
	t.Helper()
	raw, err := json.Marshal(hooks.State())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "token of") {
		t.Errorf("State() = %s, want no token", raw)
	}
	state := map[string]any{}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state["ttl"] = 1
	if raw, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	restored, err := rs.Restore("o/r", raw)
	if err != nil || restored == nil {
		t.Fatalf("Restore(%s) = %v, %v, want hooks", raw, restored, err)
	}
	return restored
}

// onlyCheck returns the one check of #7.
func onlyCheck(t *testing.T, gh *githubtest.GitHub) githubtest.CheckRun {
	t.Helper()
	checks := gh.Issue(7).CheckRuns
	if len(checks) != 1 {
		t.Fatalf("checks = %+v, want one", checks)
	}
	return checks[0]
}

func wantConclusion(t *testing.T, gh *githubtest.GitHub, conclusion, reason string) {
	t.Helper()
	check := onlyCheck(t, gh)
	if check.Status != StatusCompleted || check.Conclusion != conclusion || !strings.Contains(check.Summary, reason) {
		t.Errorf("check = %+v, want completed as %s with a summary that has %q", check, conclusion, reason)
	}
}

func TestCheckEndsWithRun(t *testing.T) {
	succeeded := reconcile.End{Result: reconcile.Succeeded, GuestToken: guestToken}
	tests := map[string]struct {
		file       string
		end        reconcile.End
		conclusion string
		reason     string
	}{
		"no findings":           {passingFile, succeeded, ConclusionSuccess, "No findings"},
		"blocking finding":      {blockingFile, succeeded, ConclusionFailure, "1 blocking finding"},
		"no report":             {"", succeeded, ConclusionNeutral, "did not report"},
		"invalid file":          {"{", succeeded, ConclusionNeutral, "not valid JSON"},
		"token in file":         {`{"summary": "` + guestToken + `", "findings": []}`, succeeded, ConclusionNeutral, "GitHub token"},
		"token, not known":      {`{"summary": "` + guestToken + `", "findings": []}`, reconcile.End{Result: reconcile.Succeeded}, ConclusionNeutral, "GitHub token"},
		"failed":                {passingFile, reconcile.End{Result: reconcile.Failed, ExitCode: 3}, ConclusionNeutral, "exit code 3"},
		"timed out":             {passingFile, reconcile.End{Result: reconcile.Failed, ExitCode: 1, TimedOut: true}, ConclusionNeutral, "out of time"},
		"interrupted":           {passingFile, reconcile.End{Result: reconcile.Failed}, ConclusionNeutral, "interrupted"},
		"microVM never started": {"", reconcile.End{Result: reconcile.NotStarted, ExitCode: 125}, ConclusionNeutral, "never started"},
	}
	for name, tc := range tests {
		for _, restarted := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " after a restart"}[restarted], func(t *testing.T) {
				rs, gh := newReviews(t)
				hooks, dir := startReview(t, rs)
				if check := onlyCheck(t, gh); check.Name != reviewName || check.Status != StatusInProgress {
					t.Fatalf("check after Before = %+v, want %s in progress", check, reviewName)
				}
				if tc.file != "" {
					writeReview(t, dir, tc.file)
				}
				if restarted {
					hooks = restart(t, rs, hooks)
				}
				hooks.After(t.Context(), tc.end)

				wantConclusion(t, gh, tc.conclusion, tc.reason)
				if check := onlyCheck(t, gh); strings.Contains(check.Title+check.Summary+check.Text, guestToken) {
					t.Errorf("check = %+v, want it without the run's token", check)
				}
				for _, w := range gh.Writes() {
					if w.Token != checksToken {
						t.Errorf("%s %s used token %q, want %q", w.Method, w.Path, w.Token, checksToken)
					}
				}
			})
		}
	}
}

func TestPublishedResultIsKept(t *testing.T) {
	rs, gh := newReviews(t)
	hooks, dir := startReview(t, rs)
	early := restart(t, rs, nextHooks(t, rs)) // saved before Before
	writeReview(t, dir, blockingFile)
	hooks.After(t.Context(), reconcile.End{Result: reconcile.Succeeded, GuestToken: guestToken})
	writes := len(gh.Writes())

	for name, again := range map[string]reconcile.Hooks{
		"same hooks":                  hooks,
		"after a restart":             restart(t, rs, hooks),
		"after a restart, without ID": early,
	} {
		again.After(t.Context(), reconcile.End{Result: reconcile.Failed})
		if got := len(gh.Writes()); got != writes {
			t.Errorf("%s: writes = %d, want still %d", name, got, writes)
		}
	}
	wantConclusion(t, gh, ConclusionFailure, "1 blocking finding")
}

// hl-agentd can stop after Before started the check, but before its ID is saved.
func TestRestoreWithoutCheckID(t *testing.T) {
	rs, gh := newReviews(t, run("github-actions", "test", "completed", "success"))
	hooks := nextHooks(t, rs)
	restored := restart(t, rs, hooks)
	restored.After(t.Context(), reconcile.End{Result: reconcile.Failed})
	if writes := gh.Writes(); len(writes) != 0 {
		t.Fatalf("without a check: writes = %+v, want none", writes)
	}

	if _, err := hooks.Before(t.Context()); err != nil {
		t.Fatal(err)
	}
	restored.After(t.Context(), reconcile.End{Result: reconcile.Failed})
	checks := gh.Issue(7).CheckRuns
	if len(checks) != 2 || checks[0].Conclusion != ConclusionSuccess || checks[1].Conclusion != ConclusionNeutral {
		t.Errorf("checks = %+v, want the review's neutral and the other unchanged", checks)
	}
}

func TestRestoreStateOfAnotherReconciler(t *testing.T) {
	rs, _ := newReviews(t)
	if hooks, err := rs.Restore("o/r", json.RawMessage(`{"ttl": 1, "questionDir": "/q"}`)); hooks != nil || err != nil {
		t.Errorf("Restore() = %v, %v, want nil, nil", hooks, err)
	}
}

func TestBeforeTakesOverAbandonedCheck(t *testing.T) {
	abandoned := run(githubtest.CheckApp, reviewName, StatusInProgress, "")
	abandoned.ID = 40
	rs, gh := newReviews(t, abandoned)
	hooks, dir := startReview(t, rs)
	writeReview(t, dir, passingFile)
	hooks.After(t.Context(), reconcile.End{Result: reconcile.Succeeded})
	if check := onlyCheck(t, gh); check.ID != 40 || check.Conclusion != ConclusionSuccess {
		t.Errorf("check = %+v, want 40 as success", check)
	}
}

func TestAfterWithoutBefore(t *testing.T) {
	rs, gh := newReviews(t)
	hooks := nextHooks(t, rs)
	before := len(gh.Requests())
	hooks.After(t.Context(), reconcile.End{Result: reconcile.NotStarted})
	if got := gh.Requests()[before:]; len(got) != 0 {
		t.Errorf("After() sent %+v, want nothing", got)
	}
}

func TestBeforeCannotStartCheck(t *testing.T) {
	for name, created := range map[string]bool{"not created": false, "created, but the response is lost": true} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			hooks := nextHooks(t, rs)
			gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: checksPath, Times: 1, AfterEffect: created})
			if _, err := hooks.Before(t.Context()); err == nil {
				t.Fatal("Before() err = nil, want GitHub's")
			}
			if entries, err := os.ReadDir(ReviewsRoot(rs.StateDir)); err != nil || len(entries) != 0 {
				t.Errorf("review folders = %v, %v, want none", entries, err)
			}
			hooks.After(t.Context(), reconcile.End{Result: reconcile.NotStarted})
			if created {
				wantConclusion(t, gh, ConclusionNeutral, "never started")
			} else if checks := gh.Issue(7).CheckRuns; len(checks) != 0 {
				t.Errorf("checks = %+v, want none", checks)
			}
		})
	}
}

func TestSourceNeedsWhatReviewsNeed(t *testing.T) {
	for want, change := range map[string]func(*Reviews, *fleet.Agent){
		"state directory":      func(rs *Reviews, _ *fleet.Agent) { rs.StateDir = "" },
		"GitHub auth":          func(rs *Reviews, _ *fleet.Agent) { rs.Auth = nil },
		"its own binary":       func(rs *Reviews, _ *fleet.Agent) { rs.ToolBinary = "" },
		"needs checksIdentity": func(_ *Reviews, a *fleet.Agent) { a.ChecksIdentity = "" },
	} {
		t.Run(want, func(t *testing.T) {
			rs, _ := newReviews(t)
			agent := reviewAgent()
			change(rs, &agent)
			if _, err := rs.Source("reviewer", agent); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Source() err = %v, want one about %s", err, want)
			}
		})
	}
}

func TestSourceFromReconciler(t *testing.T) {
	rs, _ := newReviews(t)
	agent := reviewAgent()
	src, err := rs.Source("reviewer", agent)
	if err != nil {
		t.Fatal(err)
	}
	if src.CheckName != "hl-agents/reviewer" || !src.Selector.SkipAssigned {
		t.Errorf("Source() = %+v, want check hl-agents/reviewer that skips assigned pull requests", src)
	}

	agent.Reconciler.GitHubReviews = &fleet.GitHubReviewsReconciler{
		BranchPrefix: "agent/", Label: "review", ExcludeLabels: []string{"skip-review"}, Authors: []string{"alice"},
		SkipAssigned: new(false), Paths: []string{"cmd/*"}, CheckName: "review",
	}
	if src, err = rs.Source("reviewer", agent); err != nil {
		t.Fatal(err)
	}
	want := reconcile.PRSelector{BranchPrefix: "agent/", Label: "review", ExcludeLabels: []string{"skip-review"}, Authors: []string{"alice"}}
	if src.CheckName != "review" || !reflect.DeepEqual(src.Selector, want) || !slices.Equal(src.Paths, []string{"cmd/*"}) {
		t.Errorf("Source() has check %q, selector %+v and paths %q, want review, %+v and cmd/*", src.CheckName, src.Selector, src.Paths, want)
	}
}

// Tokens of another octo-sts server write checks as another app.
func TestBeforeRefusesCheckOfAnotherApp(t *testing.T) {
	rs, gh := newReviews(t)
	rs.CheckApp = "other-sts"
	hooks := nextHooks(t, rs)
	if _, err := hooks.Before(t.Context()); err == nil || !strings.Contains(err.Error(), `"octo-sts"`) || !strings.Contains(err.Error(), `"other-sts"`) {
		t.Errorf("Before() err = %v, want one that names both apps", err)
	}
	hooks.After(t.Context(), reconcile.End{Result: reconcile.NotStarted})
	wantConclusion(t, gh, ConclusionNeutral, "never started")
}

func TestAnnotationsNeedChangedLines(t *testing.T) {
	for name, tc := range map[string]struct{ failures, want int }{
		"read":          {0, 1},
		"can't be read": {1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			rs, gh := newReviews(t)
			hooks, dir := startReview(t, rs)
			writeReview(t, dir, blockingFile)
			gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r/pulls/7/files", Times: tc.failures})
			hooks.After(t.Context(), reconcile.End{Result: reconcile.Succeeded})
			wantConclusion(t, gh, ConclusionFailure, "1 blocking finding")
			if got := onlyCheck(t, gh).Annotations; got != tc.want {
				t.Errorf("annotations = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAfterTriesAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		failure     githubtest.Failure
		wantUpdates int
	}{
		"update fails":     {githubtest.Failure{Method: http.MethodPatch, Path: checksPath + "/1", Times: 2}, 3},
		"response is lost": {githubtest.Failure{Method: http.MethodPatch, Path: checksPath + "/1", Times: 1, AfterEffect: true}, 1},
		"read fails":       {githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r/commits/" + sha1 + "/check-runs", Times: 2}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rs, gh := newReviews(t)
				hooks, dir := startReview(t, rs)
				writeReview(t, dir, passingFile)
				gh.Fail(tc.failure)
				hooks.After(t.Context(), reconcile.End{Result: reconcile.Succeeded})
				wantConclusion(t, gh, ConclusionSuccess, "No findings")
				updates := slices.DeleteFunc(gh.Writes(), func(r githubtest.Request) bool { return r.Method != http.MethodPatch })
				if len(updates) != tc.wantUpdates {
					t.Errorf("updates = %d, want %d", len(updates), tc.wantUpdates)
				}
			})
		})
	}
}

func TestAfterGivesUpWhenItsTimeIsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, _ := startReview(t, rs)
		gh.Fail(githubtest.Failure{Method: http.MethodPatch, Path: checksPath + "/1", Times: 1000})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		hooks.After(ctx, reconcile.End{Result: reconcile.Failed})
		if took := time.Since(start); took != time.Minute {
			t.Errorf("After() took %v, want %v", took, time.Minute)
		}
	})
}

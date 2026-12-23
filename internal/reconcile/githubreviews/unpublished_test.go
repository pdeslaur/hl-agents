package githubreviews

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// afterInOutage calls After with time for one attempt, and has GitHub refuse updates of check 1 for that attempt and
// for the next polls.
func afterInOutage(t *testing.T, gh *githubtest.GitHub, hooks reconcile.Hooks, end reconcile.End, polls int) {
	t.Helper()
	gh.Fail(githubtest.Failure{Method: http.MethodPatch, Path: checksPath + "/1", Times: 1 + polls})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	hooks.After(ctx, end)
	if check := onlyCheck(t, gh); check.Status != StatusInProgress {
		t.Fatalf("check after the outage = %+v, want it in progress", check)
	}
}

func poll(t *testing.T, rs *Reviews) *reconcile.WorkItem {
	t.Helper()
	src, err := rs.Source("reviewer", reviewAgent())
	if err != nil {
		t.Fatal(err)
	}
	item, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil {
		t.Fatalf("Next() err = %v", err)
	}
	return item
}

// restartDaemon returns Reviews that share only the state directory and GitHub with rs.
func restartDaemon(rs *Reviews) *Reviews {
	return &Reviews{StateDir: rs.StateDir, Auth: rs.Auth, Client: rs.Client, ToolBinary: rs.ToolBinary}
}

func succeededRun() reconcile.End {
	return reconcile.End{Result: reconcile.Succeeded, GuestToken: guestToken}
}

func TestResultIsPublishedAtLaterPoll(t *testing.T) {
	for name, change := range map[string]func(gh *githubtest.GitHub){
		"open": func(*githubtest.GitHub) {},
		"closed": func(gh *githubtest.GitHub) {
			pr := gh.Issue(7)
			pr.State = "closed"
			gh.AddIssue(pr)
		},
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " after a restart"}[restarted], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					rs, gh := newReviews(t)
					hooks, dir := startReview(t, rs)
					writeReview(t, dir, blockingFile)
					afterInOutage(t, gh, hooks, succeededRun(), 1)
					if err := os.RemoveAll(dir); err != nil {
						t.Fatal(err)
					}
					change(gh)
					if restarted {
						rs = restartDaemon(rs)
					}

					if item := poll(t, rs); item != nil {
						t.Errorf("poll during the outage = %+v, want no second review", item)
					}
					if check := onlyCheck(t, gh); check.Status != StatusInProgress {
						t.Fatalf("check during the outage = %+v, want it in progress", check)
					}
					if item := poll(t, rs); item != nil {
						t.Errorf("poll after the outage = %+v, want no second review", item)
					}
					wantConclusion(t, gh, ConclusionFailure, "1 blocking finding")
					if check := onlyCheck(t, gh); check.Annotations != 1 {
						t.Errorf("annotations = %d, want 1", check.Annotations)
					}

					writes := len(gh.Writes())
					poll(t, rs)
					if got := len(gh.Writes()); got != writes {
						t.Errorf("writes after another poll = %d, want still %d", got, writes)
					}
				})
			})
		}
	}
}

func TestResultIsPublishedOnOlderCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, _ := startReview(t, rs)
		afterInOutage(t, gh, hooks, reconcile.End{Result: reconcile.Failed, ExitCode: 3}, 0)
		// The fake only has checks on latest commits, so a closed pull request keeps the old one.
		old := gh.Issue(7)
		old.Number, old.State = 6, "closed"
		gh.AddIssue(old)
		gh.AddIssue(cleanPR(7, sha2))

		if item := poll(t, rs); item == nil || item.PR.HeadSHA != sha2 {
			t.Errorf("Next() = %+v, want #7 at the new commit", item)
		}
		if checks := gh.Issue(6).CheckRuns; len(checks) != 1 || checks[0].Conclusion != ConclusionNeutral || !strings.Contains(checks[0].Summary, "exit code 3") {
			t.Errorf("checks of the old commit = %+v, want one as neutral with exit code 3", checks)
		}
	})
}

func TestCheckCompletedMeanwhileIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, dir := startReview(t, rs)
		writeReview(t, dir, blockingFile)
		afterInOutage(t, gh, hooks, succeededRun(), 0)
		pr := gh.Issue(7)
		pr.CheckRuns[0].Status, pr.CheckRuns[0].Conclusion = StatusCompleted, ConclusionSuccess
		gh.AddIssue(pr)
		writes := len(gh.Writes())

		if item := poll(t, rs); item != nil {
			t.Errorf("Next() = %+v, want nil", item)
		}
		if got := len(gh.Writes()); got != writes || onlyCheck(t, gh).Conclusion != ConclusionSuccess {
			t.Errorf("writes = %d, check = %+v, want still %d and success", got, onlyCheck(t, gh), writes)
		}
	})
}

// A restart can repeat After when the review folder is gone.
func TestRepeatedAfterKeepsSavedResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, dir := startReview(t, rs)
		writeReview(t, dir, blockingFile)
		afterInOutage(t, gh, hooks, succeededRun(), 0)

		rs = restartDaemon(rs)
		restart(t, rs, hooks).After(t.Context(), reconcile.End{Result: reconcile.Failed})
		poll(t, rs)
		wantConclusion(t, gh, ConclusionFailure, "1 blocking finding")
	})
}

func TestResultOfMissingCheckIsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, _ := startReview(t, rs)
		afterInOutage(t, gh, hooks, reconcile.End{Result: reconcile.Failed}, 0)
		pr := gh.Issue(7)
		pr.CheckRuns = nil
		gh.AddIssue(pr)
		if item := poll(t, rs); item == nil {
			t.Error("Next() = nil, want #7, whose commit has no review")
		}
	})
}

func TestResultOfMissingRepositoryIsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, _ := startReview(t, rs)
		afterInOutage(t, gh, hooks, reconcile.End{Result: reconcile.Failed}, 0)

		gone := restartDaemon(rs)
		gone.Client = &github.Client{HTTPClient: &http.Client{Transport: githubtest.Transport(http.NotFoundHandler())}}
		src, err := gone.Source("reviewer", reviewAgent())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := src.Next(t.Context(), []string{"o/r"}, nil, nil); err == nil {
			t.Error("Next() err = nil, want GitHub's")
		}
		if item := poll(t, restartDaemon(rs)); item == nil {
			t.Error("Next() = nil, want #7, whose result was dropped")
		}
	})
}

func TestSavedResultHasNoToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs, gh := newReviews(t)
		hooks, dir := startReview(t, rs)
		writeReview(t, dir, `{"summary": "`+guestToken+`", "findings": []}`)
		afterInOutage(t, gh, hooks, succeededRun(), 0)
		raw, err := os.ReadFile(unpublishedFile(rs.StateDir))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), guestToken) || strings.Contains(string(raw), checksToken) {
			t.Errorf("saved result = %s, want no token", raw)
		}
		poll(t, rs)
		wantConclusion(t, gh, ConclusionNeutral, "GitHub token")
	})
}

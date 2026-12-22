package githubreviews

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

const (
	reviewName = "hl-agents/reviewer"
	sha1       = "1111111111111111111111111111111111111111"
	sha2       = "2222222222222222222222222222222222222222"
)

// cleanPR is a pull request from the repository itself, without conflicts. It was last updated an hour ago.
func cleanPR(number int, sha string) githubtest.Issue {
	return githubtest.Issue{
		Number:         number,
		Title:          fmt.Sprintf("PR %d", number),
		IsPullRequest:  true,
		Branch:         fmt.Sprintf("agent/issue-%d", number),
		HeadSHA:        sha,
		Mergeable:      new(true),
		MergeableState: "clean",
		UpdatedAt:      time.Now().Add(-time.Hour),
	}
}

func suite(app, status, conclusion string, runs int, age time.Duration) githubtest.CheckSuite {
	return githubtest.CheckSuite{App: app, Status: status, Conclusion: conclusion, CheckRuns: runs, CreatedAt: time.Now().Add(-age)}
}

func run(app, name, status, conclusion string) githubtest.CheckRun {
	return githubtest.CheckRun{App: app, Name: name, Status: status, Conclusion: conclusion}
}

// answerFrom sends requests for path to other, and the rest to gh.
func answerFrom(other *githubtest.GitHub, path string, gh *githubtest.GitHub) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			other.ServeHTTP(w, r)
			return
		}
		gh.ServeHTTP(w, r)
	})
}

func next(t *testing.T, gh http.Handler, src Source, skip reconcile.SkipFunc) *reconcile.WorkItem {
	t.Helper()
	src.CheckName = reviewName
	src.Client = &github.Client{APIURL: "https://api.example", HTTPClient: &http.Client{Transport: githubtest.Transport(gh)}}
	item, err := src.Next(context.Background(), []string{"o/r"}, nil, skip)
	if err != nil {
		t.Fatalf("Next() err = %v", err)
	}
	return item
}

func TestSourceNextByLatestCommit(t *testing.T) {
	const hour = time.Hour
	// Functions, because ages are relative to the clock of each test's bubble.
	tests := map[string]struct {
		change func(*githubtest.Issue)
		suites func() []githubtest.CheckSuite
		runs   []githubtest.CheckRun
		app    string
		want   bool
	}{
		"CI passed": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("github-actions", "completed", "success", 3, hour)}
			},
			runs: []githubtest.CheckRun{
				run("github-actions", "test", "completed", "success"),
				run("github-actions", "release", "completed", "skipped"),
				run("chainguard", "signing", "completed", "neutral"),
			},
			want: true,
		},
		"no other checks": {want: true},
		"CI is running": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("github-actions", "in_progress", "", 1, hour)}
			},
			runs: []githubtest.CheckRun{run("github-actions", "test", "in_progress", "")},
		},
		"check of another app is running": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("ci", "completed", "success", 1, hour)}
			},
			runs: []githubtest.CheckRun{run("ci", "test", "queued", "")},
		},
		"Actions suite is queued without jobs": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("github-actions", "queued", "", 0, hour)}
			},
		},
		"later jobs of another app are still to come": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("ci", "in_progress", "", 1, hour)}
			},
			runs: []githubtest.CheckRun{run("ci", "build", "completed", "success")},
		},
		"suites of apps without checks stay queued": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("octo-sts", "queued", "", 0, hour), suite("other", "queued", "", 0, hour)}
			},
			want: true,
		},
		"pushed seconds ago, only another app's check is there": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("chainguard", "completed", "success", 1, 5*time.Second)}
			},
			runs: []githubtest.CheckRun{run("chainguard", "signing", "completed", "success")},
		},
		"opened seconds ago from an old commit": {
			change: func(pr *githubtest.Issue) { pr.UpdatedAt = time.Now() },
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("octo-sts", "queued", "", 0, hour)}
			},
		},
		"mergeability is unknown":       {change: func(pr *githubtest.Issue) { pr.Mergeable = nil }},
		"mergeability is being checked": {change: func(pr *githubtest.Issue) { pr.MergeableState = "unknown" }},
		"conflict":                      {change: func(pr *githubtest.Issue) { pr.Mergeable, pr.MergeableState = new(false), "dirty" }},
		"CI failed":                     {runs: []githubtest.CheckRun{run("github-actions", "test", "completed", "failure")}},
		"CI was cancelled":              {runs: []githubtest.CheckRun{run("github-actions", "test", "completed", "cancelled")}},
		"workflow failed before it had jobs": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("github-actions", "completed", "startup_failure", 0, hour)}
			},
		},
		"review is completed": {runs: []githubtest.CheckRun{run("octo-sts", reviewName, "completed", "success")}},
		"review failed":       {runs: []githubtest.CheckRun{run("octo-sts", reviewName, "completed", "failure")}},
		"review was abandoned": {
			suites: func() []githubtest.CheckSuite {
				return []githubtest.CheckSuite{suite("octo-sts", "in_progress", "", 1, hour)}
			},
			runs: []githubtest.CheckRun{run("octo-sts", reviewName, "in_progress", "")},
			want: true,
		},
		"another app's check has the review's name": {
			runs: []githubtest.CheckRun{run("github-actions", reviewName, "completed", "success")},
			want: true,
		},
		"another check of the review's app failed": {
			runs: []githubtest.CheckRun{run("octo-sts", "hl-agents/other", "completed", "failure")},
		},
		"review by a configured app": {
			app:  "my-sts",
			runs: []githubtest.CheckRun{run("my-sts", reviewName, "completed", "success")},
		},
		"review by the default app when another is configured": {
			app:  "my-sts",
			runs: []githubtest.CheckRun{run("octo-sts", reviewName, "completed", "success")},
			want: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pr := cleanPR(7, sha1)
				pr.CheckRuns = tc.runs
				if tc.suites != nil {
					pr.CheckSuites = tc.suites()
				}
				if tc.change != nil {
					tc.change(&pr)
				}
				gh := githubtest.New(t, "o/r", "")
				gh.AddIssue(pr)
				item := next(t, gh, Source{CheckApp: tc.app}, nil)
				if got := item != nil; got != tc.want {
					t.Fatalf("Next() = %+v, want an item: %v", item, tc.want)
				}
			})
		})
	}
}

func TestSourceNextWaitsForCIToStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := githubtest.New(t, "o/r", "")
		pr := cleanPR(7, sha1)
		pr.CheckSuites = []githubtest.CheckSuite{suite("octo-sts", "queued", "", 0, 0)}
		gh.AddIssue(pr)
		if item := next(t, gh, Source{}, nil); item != nil {
			t.Fatalf("right after the push: Next() = %+v, want nil", item)
		}
		time.Sleep(ciStartDelay)
		if item := next(t, gh, Source{}, nil); item == nil {
			t.Fatal("after ciStartDelay: Next() = nil, want #7")
		}
	})
}

func TestSourceNextReviewsNewCommit(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	reviewed := cleanPR(7, sha1)
	reviewed.CheckRuns = []githubtest.CheckRun{run("octo-sts", reviewName, "completed", "success")}
	gh.AddIssue(reviewed)
	if item := next(t, gh, Source{}, nil); item != nil {
		t.Fatalf("reviewed commit: Next() = %+v, want nil", item)
	}

	gh.AddIssue(cleanPR(7, sha2))
	item := next(t, gh, Source{}, nil)
	if item == nil || item.PR.HeadSHA != sha2 {
		t.Fatalf("new commit: Next() = %+v, want #7 at %s", item, sha2)
	}
	if item.Repo != "o/r" || item.Branch != "agent/issue-7" || !item.CheckoutExisting || item.PR.Number != 7 {
		t.Errorf("Next() = %+v, PR %+v, want #7 on its own branch", item, item.PR)
	}
}

// Attempts are counted by label, so the commits of one pull request can't share it.
func TestSourceNextLabelsEachCommit(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	used := map[string]bool{}
	skip := func(repo, label string) bool { return used[repo+" "+label] }
	for _, sha := range []string{sha1, sha2, strings.Repeat("3", 40)} {
		gh.AddIssue(cleanPR(7, sha))
		item := next(t, gh, Source{}, skip)
		if item == nil || item.PR.HeadSHA != sha {
			t.Fatalf("Next() = %+v, want commit %s", item, sha)
		}
		if want := "pr-7-" + sha[:12]; item.Label != want {
			t.Errorf("Label = %q, want %q", item.Label, want)
		}
		used["o/r "+item.Label] = true
		if item := next(t, gh, Source{}, skip); item != nil {
			t.Fatalf("Next() = %+v after its attempts are used, want nil", item)
		}
	}
}

func TestSourceNextUsesCommitPushedAfterTheList(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.AddIssue(cleanPR(7, sha2))
	// Another pull request has the old commit, so that its review can still be read.
	reviewed := cleanPR(6, sha1)
	reviewed.State = "closed"
	reviewed.CheckRuns = []githubtest.CheckRun{run("octo-sts", reviewName, "completed", "success")}
	gh.AddIssue(reviewed)
	stale := githubtest.New(t, "o/r", "")
	stale.AddIssue(cleanPR(7, sha1))

	item := next(t, answerFrom(stale, "/repos/o/r/pulls", gh), Source{}, nil)
	if item == nil || item.PR.HeadSHA != sha2 || item.Label != "pr-7-"+sha2[:12] {
		t.Fatalf("Next() = %+v, want label and commit of %s", item, sha2)
	}
}

func TestSourceNextPicksOldestReadyAndNeverForks(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	add := func(gh *githubtest.GitHub, number int, sha string, change func(*githubtest.Issue)) {
		pr := cleanPR(number, sha)
		change(&pr)
		gh.AddIssue(pr)
	}
	add(gh, 1, sha2, func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" })
	add(gh, 2, sha2, func(pr *githubtest.Issue) { pr.HeadRepoDeleted = true })
	add(gh, 3, sha1, func(pr *githubtest.Issue) {
		pr.CheckRuns = []githubtest.CheckRun{run("github-actions", "test", "in_progress", "")}
	})
	add(gh, 4, sha2, func(pr *githubtest.Issue) { pr.Labels = []string{"Skip-Review"} })
	gh.AddIssue(cleanPR(5, sha2))
	gh.AddIssue(cleanPR(6, sha2))
	// #5 looks like a fork only in the full response.
	details := githubtest.New(t, "o/r", "")
	add(details, 5, sha2, func(pr *githubtest.Issue) { pr.HeadRepo = "evil/r" })

	item := next(t, answerFrom(details, "/repos/o/r/pulls/5", gh), Source{Selector: reconcile.PRSelector{BranchPrefix: "agent/", ExcludeLabels: []string{"skip-review"}}}, nil)
	if item == nil || item.PR.Number != 6 {
		t.Fatalf("Next() = %+v, want #6", item)
	}
}

// githubPRs stops at maxCommits. A review doesn't, and doesn't even list the commits.
func TestSourceNextIgnoresNumberOfCommits(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	pr := cleanPR(7, sha1)
	pr.Commits = slices.Repeat([]githubtest.Commit{{Parents: 1}}, reconcile.DefaultMaxPRCommits+1)
	gh.AddIssue(pr)
	if item := next(t, gh, Source{}, nil); item == nil {
		t.Fatal("Next() = nil, want #7")
	}
	for _, r := range gh.Requests() {
		if r.Path == "/repos/o/r/pulls/7/commits" {
			t.Errorf("Next() sent %s %s, want no list of commits", r.Method, r.Path)
		}
	}
}

func TestSourceNextReadsEveryPageOfChecks(t *testing.T) {
	passedRuns := slices.Repeat([]githubtest.CheckRun{run("github-actions", "test", "completed", "success")}, 100)
	gh := githubtest.New(t, "o/r", "")
	pr := cleanPR(7, sha1)
	pr.CheckRuns = append(passedRuns, run("octo-sts", reviewName, "completed", "success"))
	gh.AddIssue(pr)
	if item := next(t, gh, Source{}, nil); item != nil {
		t.Errorf("review on page 2 of the runs: Next() = %+v, want nil", item)
	}

	queued := slices.Repeat([]githubtest.CheckSuite{suite("octo-sts", "queued", "", 0, time.Hour)}, 100)
	pr.CheckRuns = nil
	pr.CheckSuites = append(queued, suite("github-actions", "queued", "", 0, time.Hour))
	gh.AddIssue(pr)
	if item := next(t, gh, Source{}, nil); item != nil {
		t.Errorf("queued Actions suite on page 2: Next() = %+v, want nil", item)
	}
}

func TestSourceNextErrors(t *testing.T) {
	src := Source{Client: &github.Client{HTTPClient: &http.Client{Transport: githubtest.Transport(http.NotFoundHandler())}}}
	if _, err := src.Next(context.Background(), []string{"o/r"}, nil, nil); err == nil || !strings.Contains(err.Error(), "check name") {
		t.Errorf("without a check name: err = %v, want one that names it", err)
	}
	src.CheckName = reviewName
	if _, err := src.Next(context.Background(), []string{"o/r"}, nil, nil); err == nil || !strings.Contains(err.Error(), "all repositories failed") {
		t.Errorf("GitHub fails: err = %v, want all repositories failed", err)
	}
}

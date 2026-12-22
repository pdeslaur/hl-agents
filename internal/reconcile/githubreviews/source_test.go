package githubreviews

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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

type object = map[string]any

// fakeRepo is o/r on GitHub, with checks and suites by commit.
type fakeRepo struct {
	listed  []object
	details map[int]object
	suites  map[string][]object
	runs    map[string][]object
}

// addPR opens a pull request from head repository from. It was last updated an hour ago.
func (f *fakeRepo) addPR(number int, from, sha string) object {
	pr := object{
		"number":          number,
		"title":           fmt.Sprintf("PR %d", number),
		"mergeable":       true,
		"mergeable_state": "clean",
		"updated_at":      ago(time.Hour),
		"head":            object{"ref": fmt.Sprintf("agent/issue-%d", number), "sha": sha, "repo": object{"full_name": from}},
		"base":            object{"ref": "main", "repo": object{"full_name": "o/r"}},
	}
	f.listed = append(f.listed, pr)
	if f.details == nil {
		f.details = map[int]object{}
	}
	f.details[number] = pr
	return pr
}

func (f *fakeRepo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/repos/o/r/")
	if path == "pulls" {
		_ = json.NewEncoder(w).Encode(page(w, r, f.listed))
		return
	}
	if number, ok := strings.CutPrefix(path, "pulls/"); ok {
		n, _ := strconv.Atoi(number)
		_ = json.NewEncoder(w).Encode(f.details[n])
		return
	}
	commit, list, _ := strings.Cut(strings.TrimPrefix(path, "commits/"), "/")
	switch list {
	case "check-suites":
		_ = json.NewEncoder(w).Encode(object{"check_suites": page(w, r, f.suites[commit])})
	case "check-runs":
		_ = json.NewEncoder(w).Encode(object{"check_runs": page(w, r, f.runs[commit])})
	default:
		http.Error(w, "unexpected request "+r.URL.String(), http.StatusTeapot)
	}
}

func page(w http.ResponseWriter, r *http.Request, items []object) []object {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	n = max(n, 1)
	last := min(n*100, len(items))
	if last < len(items) {
		next := url.URL{Scheme: "https", Host: "api.example", Path: r.URL.Path, RawQuery: fmt.Sprintf("per_page=100&page=%d", n+1)}
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next.String()))
	}
	return items[(n-1)*100 : last]
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func suite(app, status, conclusion string, runs int, age time.Duration) object {
	return object{"app": object{"slug": app}, "status": status, "conclusion": conclusion, "latest_check_runs_count": runs, "created_at": ago(age)}
}

func run(app, name, status, conclusion string) object {
	return object{"app": object{"slug": app}, "name": name, "status": status, "conclusion": conclusion}
}

func next(t *testing.T, f *fakeRepo, src Source, skip reconcile.SkipFunc) *reconcile.WorkItem {
	t.Helper()
	src.CheckName = reviewName
	src.Client = &github.Client{APIURL: "https://api.example", HTTPClient: &http.Client{Transport: githubtest.Transport(f)}}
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
		pr     object
		suites func() []object
		runs   []object
		app    string
		want   bool
	}{
		"CI passed": {
			suites: func() []object { return []object{suite("github-actions", "completed", "success", 3, hour)} },
			runs: []object{
				run("github-actions", "test", "completed", "success"),
				run("github-actions", "release", "completed", "skipped"),
				run("chainguard", "signing", "completed", "neutral"),
			},
			want: true,
		},
		"no other checks": {want: true},
		"CI is running": {
			suites: func() []object { return []object{suite("github-actions", "in_progress", "", 1, hour)} },
			runs:   []object{run("github-actions", "test", "in_progress", "")},
		},
		"check of another app is running": {
			suites: func() []object { return []object{suite("ci", "completed", "success", 1, hour)} },
			runs:   []object{run("ci", "test", "queued", "")},
		},
		"Actions suite is queued without jobs": {
			suites: func() []object { return []object{suite("github-actions", "queued", "", 0, hour)} },
		},
		"later jobs of another app are still to come": {
			suites: func() []object { return []object{suite("ci", "in_progress", "", 1, hour)} },
			runs:   []object{run("ci", "build", "completed", "success")},
		},
		"suites of apps without checks stay queued": {
			suites: func() []object {
				return []object{suite("octo-sts", "queued", "", 0, hour), suite("other", "queued", "", 0, hour)}
			},
			want: true,
		},
		"pushed seconds ago, only another app's check is there": {
			suites: func() []object { return []object{suite("chainguard", "completed", "success", 1, 5*time.Second)} },
			runs:   []object{run("chainguard", "signing", "completed", "success")},
		},
		"opened seconds ago from an old commit": {
			pr:     object{"updated_at": "now"},
			suites: func() []object { return []object{suite("octo-sts", "queued", "", 0, hour)} },
		},
		"mergeability is unknown":       {pr: object{"mergeable": nil}},
		"mergeability is being checked": {pr: object{"mergeable_state": "unknown"}},
		"conflict":                      {pr: object{"mergeable": false, "mergeable_state": "dirty"}},
		"CI failed":                     {runs: []object{run("github-actions", "test", "completed", "failure")}},
		"CI was cancelled":              {runs: []object{run("github-actions", "test", "completed", "cancelled")}},
		"workflow failed before it had jobs": {
			suites: func() []object { return []object{suite("github-actions", "completed", "startup_failure", 0, hour)} },
		},
		"review is completed": {runs: []object{run("octo-sts", reviewName, "completed", "success")}},
		"review failed":       {runs: []object{run("octo-sts", reviewName, "completed", "failure")}},
		"review was abandoned": {
			suites: func() []object { return []object{suite("octo-sts", "in_progress", "", 1, hour)} },
			runs:   []object{run("octo-sts", reviewName, "in_progress", "")},
			want:   true,
		},
		"another app's check has the review's name": {
			runs: []object{run("github-actions", reviewName, "completed", "success")},
			want: true,
		},
		"another check of the review's app failed": {
			runs: []object{run("octo-sts", "hl-agents/other", "completed", "failure")},
		},
		"review by a configured app": {
			app:  "my-sts",
			runs: []object{run("my-sts", reviewName, "completed", "success")},
		},
		"review by the default app when another is configured": {
			app:  "my-sts",
			runs: []object{run("octo-sts", reviewName, "completed", "success")},
			want: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeRepo{runs: map[string][]object{sha1: tc.runs}}
				pr := f.addPR(7, "o/r", sha1)
				for k, v := range tc.pr {
					if v == "now" {
						v = ago(0)
					}
					pr[k] = v
				}
				if tc.suites != nil {
					f.suites = map[string][]object{sha1: tc.suites()}
				}
				item := next(t, f, Source{CheckApp: tc.app}, nil)
				if got := item != nil; got != tc.want {
					t.Fatalf("Next() = %+v, want an item: %v", item, tc.want)
				}
			})
		})
	}
}

func TestSourceNextWaitsForCIToStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeRepo{suites: map[string][]object{sha1: {suite("octo-sts", "queued", "", 0, 0)}}}
		f.addPR(7, "o/r", sha1)
		if item := next(t, f, Source{}, nil); item != nil {
			t.Fatalf("right after the push: Next() = %+v, want nil", item)
		}
		time.Sleep(ciStartDelay)
		if item := next(t, f, Source{}, nil); item == nil {
			t.Fatal("after ciStartDelay: Next() = nil, want #7")
		}
	})
}

func TestSourceNextReviewsNewCommit(t *testing.T) {
	f := &fakeRepo{runs: map[string][]object{sha1: {run("octo-sts", reviewName, "completed", "success")}}}
	pr := f.addPR(7, "o/r", sha1)
	if item := next(t, f, Source{}, nil); item != nil {
		t.Fatalf("reviewed commit: Next() = %+v, want nil", item)
	}

	pr["head"].(object)["sha"] = sha2
	item := next(t, f, Source{}, nil)
	if item == nil || item.PR.HeadSHA != sha2 {
		t.Fatalf("new commit: Next() = %+v, want #7 at %s", item, sha2)
	}
	if item.Repo != "o/r" || item.Branch != "agent/issue-7" || !item.CheckoutExisting || item.PR.Number != 7 {
		t.Errorf("Next() = %+v, PR %+v, want #7 on its own branch", item, item.PR)
	}
}

// Attempts are counted by label, so the commits of one pull request can't share it.
func TestSourceNextLabelsEachCommit(t *testing.T) {
	f := &fakeRepo{}
	pr := f.addPR(7, "o/r", sha1)
	used := map[string]bool{}
	skip := func(repo, label string) bool { return used[repo+" "+label] }
	for _, sha := range []string{sha1, sha2, strings.Repeat("3", 40)} {
		pr["head"].(object)["sha"] = sha
		item := next(t, f, Source{}, skip)
		if item == nil || item.PR.HeadSHA != sha {
			t.Fatalf("Next() = %+v, want commit %s", item, sha)
		}
		if want := "pr-7-" + sha[:12]; item.Label != want {
			t.Errorf("Label = %q, want %q", item.Label, want)
		}
		used["o/r "+item.Label] = true
		if item := next(t, f, Source{}, skip); item != nil {
			t.Fatalf("Next() = %+v after its attempts are used, want nil", item)
		}
	}
}

func TestSourceNextUsesCommitPushedAfterTheList(t *testing.T) {
	f := &fakeRepo{runs: map[string][]object{sha1: {run("octo-sts", reviewName, "completed", "success")}}}
	f.addPR(7, "o/r", sha2)
	f.listed = nil
	stale := (&fakeRepo{}).addPR(7, "o/r", sha1)
	f.listed = append(f.listed, stale)

	item := next(t, f, Source{}, nil)
	if item == nil || item.PR.HeadSHA != sha2 || item.Label != "pr-7-"+sha2[:12] {
		t.Fatalf("Next() = %+v, want label and commit of %s", item, sha2)
	}
}

func TestSourceNextPicksOldestReadyAndNeverForks(t *testing.T) {
	f := &fakeRepo{runs: map[string][]object{sha1: {run("github-actions", "test", "in_progress", "")}}}
	f.addPR(1, "evil/r", sha2)
	f.addPR(2, "o/r", sha2)["head"].(object)["repo"] = nil
	f.addPR(3, "o/r", sha1)
	f.addPR(4, "o/r", sha2)["labels"] = []object{{"name": "Skip-Review"}}
	f.addPR(5, "o/r", sha2)
	f.addPR(6, "o/r", sha2)
	// #5 looks like a fork only in the full response.
	fork := (&fakeRepo{}).addPR(5, "evil/r", sha2)
	f.details[5] = fork

	item := next(t, f, Source{Selector: reconcile.PRSelector{BranchPrefix: "agent/", ExcludeLabels: []string{"skip-review"}}}, nil)
	if item == nil || item.PR.Number != 6 {
		t.Fatalf("Next() = %+v, want #6", item)
	}
}

// githubPRs stops at maxCommits. A review doesn't, and doesn't even list the commits.
func TestSourceNextIgnoresNumberOfCommits(t *testing.T) {
	f := &fakeRepo{}
	f.addPR(7, "o/r", sha1)["commits"] = reconcile.DefaultMaxPRCommits + 1
	if item := next(t, f, Source{}, nil); item == nil {
		t.Fatal("Next() = nil, want #7")
	}
}

func TestSourceNextReadsEveryPageOfChecks(t *testing.T) {
	passedRuns := slices.Repeat([]object{run("github-actions", "test", "completed", "success")}, 100)
	f := &fakeRepo{runs: map[string][]object{sha1: append(passedRuns, run("octo-sts", reviewName, "completed", "success"))}}
	f.addPR(7, "o/r", sha1)
	if item := next(t, f, Source{}, nil); item != nil {
		t.Errorf("review on page 2 of the runs: Next() = %+v, want nil", item)
	}

	queued := slices.Repeat([]object{suite("octo-sts", "queued", "", 0, time.Hour)}, 100)
	f.runs = nil
	f.suites = map[string][]object{sha1: append(queued, suite("github-actions", "queued", "", 0, time.Hour))}
	if item := next(t, f, Source{}, nil); item != nil {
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

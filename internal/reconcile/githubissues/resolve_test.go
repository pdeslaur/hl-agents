package githubissues

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

func resolveIssue(t *testing.T, src *Source, key string) *reconcile.WorkItem {
	t.Helper()
	item, err := src.Resolver([]string{askRepo}, nil).Resolve(t.Context(), key)
	if err != nil {
		t.Fatalf("Resolve(%s) error = %v", key, err)
	}
	return item
}

func TestResolveGivesItemOfNext(t *testing.T) {
	var resets []string
	qs, _ := newQuestions(t, &resets)
	src := qs.Source("worker", askingAgent())
	want, err := src.Next(t.Context(), []string{askRepo}, nil, nil)
	if err != nil || want == nil {
		t.Fatalf("Next() = %+v, %v, want issue 1", want, err)
	}

	got := resolveIssue(t, src, "O/R/issue-1")
	if got == nil || got.Hooks == nil {
		t.Fatalf("Resolve() = %+v, want an item with hooks", got)
	}
	gotRun, wantRun := got.Hooks.(*questionRun), want.Hooks.(*questionRun)
	if gotRun.agentName != wantRun.agentName || gotRun.repo != wantRun.repo || gotRun.issue != wantRun.issue {
		t.Errorf("Hooks are for %s %s#%d, want %s %s#%d", gotRun.agentName, gotRun.repo, gotRun.issue, wantRun.agentName, wantRun.repo, wantRun.issue)
	}
	got.Hooks, want.Hooks = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Resolve() = %+v, want %+v as from Next", got, want)
	}
}

func TestResolveNothingToDo(t *testing.T) {
	filter := Filter{
		Label:         "agent",
		ExcludeLabels: []string{"needs-human"},
		Authors:       []string{"alice"},
		Any:           []Rule{{Label: "ready"}},
	}
	tests := []struct {
		name   string
		change func(*githubtest.Issue)
		pr     *githubtest.Issue
		want   bool
	}{
		{name: "still needs work", want: true},
		{name: "label in another case", change: func(i *githubtest.Issue) { i.Labels = []string{"Agent", "ready"} }, want: true},
		{name: "closed", change: func(i *githubtest.Issue) { i.State = "closed" }},
		{name: "blocked", change: func(i *githubtest.Issue) { i.OpenBlockers = 1 }},
		{name: "open sub-issue", change: func(i *githubtest.Issue) { i.SubIssues = 1 }},
		{name: "without the label", change: func(i *githubtest.Issue) { i.Labels = []string{"ready"} }},
		{name: "excluded label", change: func(i *githubtest.Issue) { i.Labels = append(i.Labels, "Needs-Human") }},
		{name: "another author", change: func(i *githubtest.Issue) { i.Author = "mallory" }},
		{name: "no rule matches", change: func(i *githubtest.Issue) { i.Labels = []string{"agent"} }},
		{name: "pull request", change: func(i *githubtest.Issue) { i.IsPullRequest = true }},
		{name: "another number", change: func(i *githubtest.Issue) { i.Number = 8 }},
		{name: "open pull request", pr: &githubtest.Issue{}},
		{name: "merged pull request", pr: &githubtest.Issue{State: "closed", MergedAt: time.Now()}},
		{name: "pull request closed without a merge", pr: &githubtest.Issue{State: "closed"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := githubtest.New(t, askRepo, "")
			issue := githubtest.Issue{Number: 7, Author: "Alice", Labels: []string{"agent", "ready"}}
			if tt.change != nil {
				tt.change(&issue)
			}
			gh.AddIssue(issue)
			if tt.pr != nil {
				tt.pr.Number, tt.pr.IsPullRequest, tt.pr.Branch = 20, true, "agent/issue-7"
				gh.AddIssue(*tt.pr)
			}
			item := resolveIssue(t, &Source{Filter: filter, Client: testClient(gh)}, "o/r/issue-7")
			if got := item != nil; got != tt.want {
				t.Errorf("Resolve() = %+v, want an item: %t", item, tt.want)
			}
		})
	}
}

func TestResolveRequiresEveryLabelInList(t *testing.T) {
	gh := githubtest.New(t, askRepo, "")
	gh.AddIssue(githubtest.Issue{Number: 1, Labels: []string{"agent"}})
	gh.AddIssue(githubtest.Issue{Number: 2, Labels: []string{"agent", "ready"}})
	src := &Source{Filter: Filter{Label: "agent,ready"}, Client: testClient(gh)}
	if item := resolveIssue(t, src, "o/r/issue-1"); item != nil {
		t.Errorf("Resolve() with one of the labels = %+v, want nothing", item)
	}
	if item := resolveIssue(t, src, "o/r/issue-2"); item == nil {
		t.Error("Resolve() with both labels = nil, want an item")
	}
}

func TestResolveTransferredIssue(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number": 3, "state": "open"}`))
	})
	if item := resolveIssue(t, &Source{Client: testClient(h)}, "o/r/issue-7"); item != nil {
		t.Errorf("Resolve() = %+v, want nothing: the issue is in another repository", item)
	}
}

func TestResolveErrors(t *testing.T) {
	for _, key := range []string{"issue-7", "o/r/pr-7", "o/r/issue-x", "o/r/issue-0"} {
		h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) })
		if item, err := (&Source{Client: testClient(h)}).Resolver([]string{askRepo}, nil).Resolve(t.Context(), key); err == nil {
			t.Errorf("Resolve(%q) = %+v, want an error", key, item)
		}
	}

	for _, path := range []string{"/repos/o/r/issues/7", "/repos/o/r/pulls"} {
		gh := githubtest.New(t, askRepo, "")
		gh.AddIssue(githubtest.Issue{Number: 7})
		gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: path, Times: 1})
		if item, err := (&Source{Client: testClient(gh)}).Resolver([]string{askRepo}, nil).Resolve(t.Context(), "o/r/issue-7"); err == nil {
			t.Errorf("Resolve() when %s fails = %+v, want an error", path, item)
		}
	}
}

func TestResolveOpenQuestion(t *testing.T) {
	var resets []string
	qs, _ := newQuestions(t, &resets)
	ask(t, qs, 1)
	src := qs.Source("worker", askingAgent())
	if item := resolveIssue(t, src, "o/r/issue-1"); item != nil {
		t.Errorf("Resolve() = %+v, want nothing: the question is open", item)
	}
	if item := resolveIssue(t, src, "o/r/issue-2"); item == nil {
		t.Error("Resolve() = nil for an issue without a question, want an item")
	}
}

func TestResolveRecordsAnswer(t *testing.T) {
	var resets []string
	qs, gh := newQuestions(t, &resets)
	ask(t, qs, 1)
	answer(gh, 1)

	item := resolveIssue(t, qs.Source("worker", askingAgent()), "o/r/issue-1")
	if item == nil || !strings.Contains(item.Issue.Body, "> Option 2: --bar") {
		t.Fatalf("Resolve() = %+v, want an item with the answer in its body", item)
	}
	if want := []string{"worker o/r issue-1"}; !slices.Equal(resets, want) {
		t.Errorf("attempts reset for %q, want %q", resets, want)
	}
}

func TestResolveQuestionCheckFails(t *testing.T) {
	var resets []string
	qs, gh := newQuestions(t, &resets)
	ask(t, qs, 1)
	answer(gh, 1)
	gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r/issues/1/comments", Times: 1})
	resolver := qs.Source("worker", askingAgent()).Resolver([]string{askRepo}, nil)
	if item, err := resolver.Resolve(t.Context(), "o/r/issue-1"); err == nil {
		t.Errorf("Resolve() = %+v, want an error", item)
	}
}

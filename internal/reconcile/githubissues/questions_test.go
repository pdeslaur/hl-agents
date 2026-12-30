package githubissues

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const askRepo = "o/r"

type fakeMinter struct{}

func (fakeMinter) Token(_ context.Context, req githubauth.TokenRequest) (string, error) {
	if req.Agent != "" {
		return "", fmt.Errorf("token of host-only identity %q requested for agent %q", req.Identity, req.Agent)
	}
	return "tok-" + req.Identity, nil
}

func askingAgent() fleet.Agent {
	return fleet.Agent{
		STSIdentity:      "runner",
		QuestionIdentity: "asker",
		Reconciler:       &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: "agent"}},
	}
}

// newQuestions has the open issues 1 and 2, and adds the work items whose attempts are reset to *resets.
func newQuestions(t *testing.T, resets *[]string) (*Questions, *githubtest.GitHub) {
	t.Helper()
	store, err := OpenQuestions(filepath.Join(t.TempDir(), "questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	gh := githubtest.New(t, askRepo, "")
	for _, n := range []int{1, 2} {
		gh.AddIssue(githubtest.Issue{Number: n, Title: "t", Body: "Add a flag.", Labels: []string{"agent"}})
	}
	return &Questions{
		Store:      store,
		Auth:       fakeMinter{},
		Client:     &github.Client{HTTPClient: gh.HTTPClient()},
		StateDir:   t.TempDir(),
		ToolBinary: "/usr/bin/hl-agentd",
		ResetAttempts: func(agentName, repo, label string) error {
			*resets = append(*resets, agentName+" "+repo+" "+label)
			return nil
		},
	}, gh
}

func ask(t *testing.T, qs *Questions, issue int) {
	t.Helper()
	draft := askquestion.Draft{Question: "Which flag?", Options: []string{"--foo", "--bar"}, Recommendation: 1}
	if err := qs.ask(t.Context(), "worker", askingAgent(), askRepo, issue, draft, ""); err != nil {
		t.Errorf("ask() error = %v", err)
	}
}

func answer(gh *githubtest.GitHub, issue int) {
	gh.AddComment(issue, githubtest.Comment{
		Author:            "octocat",
		AuthorType:        "User",
		AuthorAssociation: "OWNER",
		Body:              "/answer 2",
		CreatedAt:         time.Now().UTC().Truncate(time.Second),
	})
}

func nextFor(t *testing.T, qs *Questions, skip reconcile.SkipFunc) *reconcile.Issue {
	t.Helper()
	item, err := qs.Source("worker", askingAgent()).Next(t.Context(), []string{askRepo}, nil, skip)
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if item == nil {
		return nil
	}
	return item.Issue
}

func TestNextAnsweredIssueFirst(t *testing.T) {
	var resets []string
	qs, gh := newQuestions(t, &resets)
	ask(t, qs, 2)
	answer(gh, 2)

	// As the dispatcher's skip does, pass over an issue without attempts left.
	skip := func(_, label string) bool { return label == "issue-2" && len(resets) == 0 }
	iss := nextFor(t, qs, skip)
	if iss == nil || iss.Number != 2 {
		t.Fatalf("Next() = %+v, want the answered issue 2", iss)
	}
	if !strings.Contains(iss.Body, "> Option 2: --bar") {
		t.Errorf("body doesn't have the answer:\n%s", iss.Body)
	}
	if want := []string{"worker o/r issue-2"}; !slices.Equal(resets, want) {
		t.Errorf("attempts reset for %q, want %q", resets, want)
	}
	if iss := nextFor(t, qs, nil); iss == nil || iss.Number != 1 {
		t.Errorf("Next() after that = %+v, want the oldest issue 1", iss)
	}
}

func TestNextPassesOverOpenQuestion(t *testing.T) {
	var resets []string
	qs, _ := newQuestions(t, &resets)
	ask(t, qs, 1)

	var asked []string
	iss := nextFor(t, qs, func(_, label string) bool {
		asked = append(asked, label)
		return false
	})
	if iss == nil || iss.Number != 2 {
		t.Fatalf("Next() = %+v, want issue 2: issue 1 has an open question", iss)
	}
	if want := []string{"issue-2"}; !slices.Equal(asked, want) {
		t.Errorf("skip called for %q, want %q", asked, want)
	}
	if len(resets) != 0 {
		t.Errorf("attempts reset for %q, want none", resets)
	}
}

func TestNextAnsweredIssueNoLongerMatches(t *testing.T) {
	var resets []string
	qs, gh := newQuestions(t, &resets)
	ask(t, qs, 2)
	answer(gh, 2)
	unlabeled := gh.Issue(2)
	unlabeled.Labels = nil
	gh.AddIssue(unlabeled)

	if iss := nextFor(t, qs, nil); iss == nil || iss.Number != 1 {
		t.Fatalf("Next() = %+v, want issue 1: issue 2 lost its label", iss)
	}
	if body := gh.Issue(2).Body; !strings.Contains(body, "> Option 2: --bar") {
		t.Errorf("answer not recorded:\n%s", body)
	}
	if _, ok := qs.Store.Get(askRepo, 2); ok {
		t.Error("question still open after its answer")
	}
}

// holdAnswer keeps back GitHub's answer to the first request with this method and path until release is closed.
func holdAnswer(qs *Questions, gh *githubtest.GitHub, method, path string) (release chan struct{}) {
	release = make(chan struct{})
	var held atomic.Bool
	qs.Client.HTTPClient = &http.Client{Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gh.ServeHTTP(w, r)
		if r.Method == method && r.URL.Path == path && held.CompareAndSwap(false, true) {
			<-release
		}
	}))}
	return release
}

func TestFollowUpWhileQuestionIsPosted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		qs, gh := newQuestions(t, new([]string))
		release := holdAnswer(qs, gh, http.MethodPost, "/repos/"+askRepo+"/issues/1/comments")
		go ask(t, qs, 1)
		synctest.Wait()
		go qs.Source("worker", askingAgent()).FollowUp(t.Context())
		synctest.Wait()
		close(release)
		synctest.Wait()

		if posts := gh.Comments(1); len(posts) != 1 {
			t.Errorf("posts = %d, want 1", len(posts))
		}
		if q, ok := qs.Store.Get(askRepo, 1); !ok || !q.Posted() {
			t.Errorf("question = %+v, %v, want it open and posted", q, ok)
		}
	})
}

func TestAnswerRecordedOnceByTwoFollowUps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var resets []string
		qs, gh := newQuestions(t, &resets)
		ask(t, qs, 1)
		answer(gh, 1)
		// The first one has read the issue, but not updated it yet.
		release := holdAnswer(qs, gh, http.MethodGet, "/repos/"+askRepo+"/issues/1")
		src := qs.Source("worker", askingAgent())
		var first, second []string
		go func() { first = src.FollowUp(t.Context()) }()
		synctest.Wait()
		go func() { second = src.FollowUp(t.Context()) }()
		synctest.Wait()
		close(release)
		synctest.Wait()

		if got, want := slices.Concat(first, second), []string{"o/r/issue-1"}; !slices.Equal(got, want) {
			t.Errorf("answered issues of both = %q, want %q", got, want)
		}
		updates := 0
		for _, r := range gh.Writes() {
			if r.Method == http.MethodPatch {
				updates++
			}
		}
		if updates != 1 {
			t.Errorf("issue updated %d times, want once", updates)
		}
		if n := strings.Count(gh.Issue(1).Body, "> Option 2: --bar"); n != 1 {
			t.Errorf("answer is in the issue %d times, want once:\n%s", n, gh.Issue(1).Body)
		}
		if want := []string{"worker o/r issue-1"}; !slices.Equal(resets, want) {
			t.Errorf("attempts reset for %q, want %q", resets, want)
		}
	})
}

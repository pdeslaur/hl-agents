package githubtest_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

// recordingTB keeps the errors that the fake reports, instead of failing the test.
type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestUnknownRequestFailsTheTest(t *testing.T) {
	tests := map[string]struct{ method, path string }{
		"path":         {http.MethodGet, "/repos/o/r/unknown"},
		"method":       {http.MethodDelete, "/repos/o/r/issues/1"},
		"repository":   {http.MethodGet, "/repos/o/other/issues"},
		"issue number": {http.MethodGet, "/repos/o/r/issues/one"},
		"issue list":   {http.MethodGet, "/repos/o/r/issues/1/events"},
		"filter":       {http.MethodGet, "/repos/o/r/issues?assignee=me"},
		"sort":         {http.MethodGet, "/repos/o/r/issues?sort=updated"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tb := &recordingTB{TB: t}
			gh := githubtest.New(tb, "o/r", "")
			gh.AddIssue(githubtest.Issue{Title: "one"})
			req, err := http.NewRequestWithContext(t.Context(), tc.method, "https://api.example"+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := gh.HTTPClient().Do(req)
			if err != nil {
				t.Fatalf("Do() err = %v", err)
			}
			defer resp.Body.Close()
			if len(tb.errors) != 1 || !strings.Contains(tb.errors[0], tc.method+" https://api.example"+tc.path) {
				t.Errorf("reported errors = %q, want one that names the request", tb.errors)
			}
			if resp.StatusCode != http.StatusNotImplemented {
				t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusNotImplemented)
			}
		})
	}
}

func TestIssues(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok")
	c := &github.Client{HTTPClient: gh.HTTPClient()}
	for i := range 101 {
		gh.AddIssue(githubtest.Issue{Title: fmt.Sprintf("issue %d", i+1), Labels: []string{"agent"}})
	}
	gh.AddIssue(githubtest.Issue{Labels: []string{"other"}})
	gh.AddIssue(githubtest.Issue{Labels: []string{"agent"}, State: "closed"})

	newest, err := c.ListOpenIssues(t.Context(), "tok", "o/r", "agent")
	if err != nil {
		t.Fatalf("ListOpenIssues() err = %v", err)
	}
	if len(newest) != 101 || newest[0].Number != 101 || newest[100].Number != 1 {
		t.Errorf("ListOpenIssues() = %+v, want issues 101 to 1", newest)
	}
	oldest, err := c.ListOldestOpenIssues(t.Context(), "tok", "o/r", "agent")
	if err != nil {
		t.Fatalf("ListOldestOpenIssues() err = %v", err)
	}
	slices.Reverse(oldest)
	if !slices.EqualFunc(oldest, newest, func(a, b github.Issue) bool { return a.Number == b.Number }) {
		t.Errorf("ListOldestOpenIssues() isn't ListOpenIssues() in reverse")
	}

	if err := c.CloseIssue(t.Context(), "tok", "o/r", 7); err != nil {
		t.Fatalf("CloseIssue() err = %v", err)
	}
	got, err := c.GetIssue(t.Context(), "tok", "o/r", 7)
	if err != nil {
		t.Fatalf("GetIssue() err = %v", err)
	}
	if got.State != "closed" || got.Title != "issue 7" {
		t.Errorf("GetIssue() = %+v, want issue 7, closed", got)
	}
	if _, err := c.GetIssue(t.Context(), "wrong", "o/r", 7); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("GetIssue() with the wrong token: err = %v, want a 401", err)
	}
}

func TestComments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := githubtest.New(t, "o/r", "")
		c := &github.Client{HTTPClient: gh.HTTPClient()}
		number := gh.AddIssue(githubtest.Issue{})
		if _, err := c.CreateComment(t.Context(), "", "o/r", number, "first"); err != nil {
			t.Fatalf("CreateComment() err = %v", err)
		}
		time.Sleep(time.Hour)
		second, err := c.CreateComment(t.Context(), "", "o/r", number, "second")
		if err != nil {
			t.Fatalf("CreateComment() err = %v", err)
		}

		all, err := c.ListComments(t.Context(), "", "o/r", number, time.Time{})
		if err != nil || len(all) != 2 || all[0].Body != "first" {
			t.Errorf("ListComments() = %+v, %v, want first and second", all, err)
		}
		recent, err := c.ListComments(t.Context(), "", "o/r", number, second.CreatedAt)
		if err != nil || len(recent) != 1 || recent[0] != second {
			t.Errorf("ListComments() since the second = %+v, %v, want %+v", recent, err, second)
		}
		got, err := c.GetComment(t.Context(), "", "o/r", second.ID)
		if err != nil || got != second {
			t.Errorf("GetComment() = %+v, %v, want %+v", got, err, second)
		}
	})
}

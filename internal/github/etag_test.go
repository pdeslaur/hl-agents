package github

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

// newETagGitHub returns a GitHub with open issues #1 to #issues, and a client
// that remembers its answers.
func newETagGitHub(t *testing.T, issues int) (*githubtest.ETags, *Client) {
	t.Helper()
	gh := &githubtest.ETags{GitHub: githubtest.New(t, "o/r", "")}
	for n := range issues {
		gh.AddIssue(githubtest.Issue{Number: n + 1, Title: "old", State: "open"})
	}
	return gh, (&Client{HTTPClient: gh.HTTPClient()}).WithETags()
}

// wantList fails the test unless listing the open issues with token returns #1
// to #issues, and uses charged requests of the rate limit.
func wantList(t *testing.T, g *githubtest.ETags, c *Client, token string, issues, charged int) []Issue {
	t.Helper()
	before := g.Charged
	got, err := c.ListOldestOpenIssues(context.Background(), token, "o/r", "")
	if err != nil {
		t.Fatalf("ListOldestOpenIssues() error = %v", err)
	}
	var numbers, want []int
	for _, i := range got {
		numbers = append(numbers, i.Number)
	}
	for n := range issues {
		want = append(want, n+1)
	}
	if !slices.Equal(numbers, want) {
		t.Fatalf("issues = %v, want #1 to #%d", numbers, issues)
	}
	if n := g.Charged - before; n != charged {
		t.Fatalf("requests that use rate limit = %d, want %d", n, charged)
	}
	return got
}

func TestETagTransportUnchangedList(t *testing.T) {
	gh, c := newETagGitHub(t, perPage+1)
	wantList(t, gh, c, "tok", perPage+1, 2)
	wantList(t, gh, c, "tok", perPage+1, 0)
	wantList(t, gh, c, "tok", perPage+1, 0)
}

func TestETagTransportChangedSecondPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage+1)
	wantList(t, gh, c, "tok", perPage+1, 2)
	gh.AddIssue(githubtest.Issue{Number: perPage + 2, Title: "new", State: "open"})

	got := wantList(t, gh, c, "tok", perPage+2, 1)
	if title := got[perPage+1].Title; title != "new" {
		t.Errorf("title of the added issue = %q, want new", title)
	}
	wantList(t, gh, c, "tok", perPage+2, 0)
}

func TestETagTransportListGrowsAfterFullPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage)
	wantList(t, gh, c, "tok", perPage, 1)
	gh.AddIssue(githubtest.Issue{Number: perPage + 1, State: "open"})

	wantList(t, gh, c, "tok", perPage+1, 1)
	wantList(t, gh, c, "tok", perPage+1, 0)
}

func TestETagTransportFullLastPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage)
	wantList(t, gh, c, "tok", perPage, 1)
	// The page after a full one is read once, to see that it's empty.
	wantList(t, gh, c, "tok", perPage, 1)
	wantList(t, gh, c, "tok", perPage, 0)
}

func TestETagTransportKeepsAnswersPerToken(t *testing.T) {
	gh, c := newETagGitHub(t, 1)
	wantList(t, gh, c, "first", 1, 1)
	wantList(t, gh, c, "second", 1, 1)
	wantList(t, gh, c, "first", 1, 0)
	wantList(t, gh, c, "second", 1, 0)
}

func TestETagTransportForgetsExpiredToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh, c := newETagGitHub(t, 1)
		wantList(t, gh, c, "first", 1, 1)
		time.Sleep(tokenLifetime)
		wantList(t, gh, c, "second", 1, 1)

		wantList(t, gh, c, "first", 1, 1)
		wantList(t, gh, c, "second", 1, 0)
	})
}

func TestETagTransportRefusedToken(t *testing.T) {
	gh, c := newETagGitHub(t, 1)
	wantList(t, gh, c, "tok", 1, 1)
	gh.Refused = "tok"
	_, err := c.ListOldestOpenIssues(context.Background(), "tok", "o/r", "")
	var status *StatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ListOldestOpenIssues() error = %v, want a 401 StatusError", err)
	}

	gh.Refused = ""
	wantList(t, gh, c, "tok", 1, 1)
}

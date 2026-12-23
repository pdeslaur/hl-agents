package github

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

// etagGitHub adds ETags to a fake GitHub as the real one does: they depend on
// the token and the body, but not on Link, and a 304 has no Link.
type etagGitHub struct {
	*githubtest.GitHub
	// charged counts the answers that use rate limit.
	charged int
	// refused is a token that gets a 401.
	refused string
}

func (g *etagGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if g.refused != "" && auth == "Bearer "+g.refused {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rec := httptest.NewRecorder()
	g.GitHub.ServeHTTP(rec, r)
	etag := fmt.Sprintf(`"%x"`, sha256.Sum256(append([]byte(auth), rec.Body.Bytes()...)))
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	g.charged++
	if link := rec.Header().Get("Link"); link != "" {
		w.Header().Set("Link", link)
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// newETagGitHub returns a GitHub with open issues #1 to #issues, and a client
// that remembers its answers.
func newETagGitHub(t *testing.T, issues int) (*etagGitHub, *Client) {
	t.Helper()
	gh := &etagGitHub{GitHub: githubtest.New(t, "o/r", "")}
	for n := range issues {
		gh.AddIssue(githubtest.Issue{Number: n + 1, Title: "old", State: "open"})
	}
	return gh, &Client{HTTPClient: &http.Client{Transport: &ETagTransport{Base: githubtest.Transport(gh)}}}
}

// wantList fails the test unless listing the open issues with token returns #1
// to #issues, and uses charged requests of the rate limit.
func (g *etagGitHub) wantList(t *testing.T, c *Client, token string, issues, charged int) []Issue {
	t.Helper()
	before := g.charged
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
	if n := g.charged - before; n != charged {
		t.Fatalf("requests that use rate limit = %d, want %d", n, charged)
	}
	return got
}

func TestETagTransportUnchangedList(t *testing.T) {
	gh, c := newETagGitHub(t, perPage+1)
	gh.wantList(t, c, "tok", perPage+1, 2)
	gh.wantList(t, c, "tok", perPage+1, 0)
	gh.wantList(t, c, "tok", perPage+1, 0)
}

func TestETagTransportChangedSecondPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage+1)
	gh.wantList(t, c, "tok", perPage+1, 2)
	gh.AddIssue(githubtest.Issue{Number: perPage + 2, Title: "new", State: "open"})

	got := gh.wantList(t, c, "tok", perPage+2, 1)
	if title := got[perPage+1].Title; title != "new" {
		t.Errorf("title of the added issue = %q, want new", title)
	}
	gh.wantList(t, c, "tok", perPage+2, 0)
}

func TestETagTransportListGrowsAfterFullPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage)
	gh.wantList(t, c, "tok", perPage, 1)
	gh.AddIssue(githubtest.Issue{Number: perPage + 1, State: "open"})

	gh.wantList(t, c, "tok", perPage+1, 1)
	gh.wantList(t, c, "tok", perPage+1, 0)
}

func TestETagTransportFullLastPage(t *testing.T) {
	gh, c := newETagGitHub(t, perPage)
	gh.wantList(t, c, "tok", perPage, 1)
	// The page after a full one is read once, to see that it's empty.
	gh.wantList(t, c, "tok", perPage, 1)
	gh.wantList(t, c, "tok", perPage, 0)
}

func TestETagTransportKeepsAnswersPerToken(t *testing.T) {
	gh, c := newETagGitHub(t, 1)
	gh.wantList(t, c, "first", 1, 1)
	gh.wantList(t, c, "second", 1, 1)
	gh.wantList(t, c, "first", 1, 0)
	gh.wantList(t, c, "second", 1, 0)
}

func TestETagTransportForgetsExpiredToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh, c := newETagGitHub(t, 1)
		gh.wantList(t, c, "first", 1, 1)
		time.Sleep(tokenLifetime)
		gh.wantList(t, c, "second", 1, 1)

		gh.wantList(t, c, "first", 1, 1)
		gh.wantList(t, c, "second", 1, 0)
	})
}

func TestETagTransportRefusedToken(t *testing.T) {
	gh, c := newETagGitHub(t, 1)
	gh.wantList(t, c, "tok", 1, 1)
	gh.refused = "tok"
	_, err := c.ListOldestOpenIssues(context.Background(), "tok", "o/r", "")
	var status *StatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ListOldestOpenIssues() error = %v, want a 401 StatusError", err)
	}

	gh.refused = ""
	gh.wantList(t, c, "tok", 1, 1)
}

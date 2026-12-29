package githubauth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// countingMinter mints a different token on each call.
type countingMinter struct {
	minted int
	err    error
}

func (m *countingMinter) Token(_ context.Context, req TokenRequest) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.minted++
	return fmt.Sprintf("%s-%d", req.Identity, m.minted), nil
}

func wantToken(t *testing.T, m Minter, repo, identity, want string) {
	t.Helper()
	wantTokenOf(t, m, TokenRequest{Repo: repo, Identity: identity}, want)
}

func wantTokenOf(t *testing.T, m Minter, req TokenRequest, want string) {
	t.Helper()
	got, err := m.Token(context.Background(), req)
	if err != nil {
		t.Fatalf("Token(%+v) error = %v", req, err)
	}
	if got != want {
		t.Fatalf("Token(%+v) = %q, want %q", req, got, want)
	}
}

func TestCachedMinterReusesTokenPerOwnerAndIdentity(t *testing.T) {
	m := &CachedMinter{Minter: &countingMinter{}}
	wantToken(t, m, "o/a", "reader", "reader-1")
	wantToken(t, m, "o/b", "reader", "reader-1")
	wantToken(t, m, "o/a", "writer", "writer-2")
	wantToken(t, m, "other/a", "reader", "reader-3")
	wantToken(t, m, "o/a", "reader", "reader-1")
}

func TestCachedMinterKeepsTokensOfAgentsApart(t *testing.T) {
	m := &CachedMinter{Minter: &countingMinter{}}
	alice := TokenRequest{Agent: "alice", Repo: "o/r", Identity: "writer"}
	bob := TokenRequest{Agent: "bob", Repo: "o/r", Identity: "writer"}
	host := TokenRequest{Repo: "o/r", Identity: "writer"}
	wantTokenOf(t, m, alice, "writer-1")
	wantTokenOf(t, m, bob, "writer-2")
	wantTokenOf(t, m, host, "writer-3")
	wantTokenOf(t, m, alice, "writer-1")
	wantTokenOf(t, m, bob, "writer-2")
	wantTokenOf(t, m, host, "writer-3")
}

func TestCachedMinterReplacesExpiringToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &CachedMinter{Minter: &countingMinter{}}
		wantToken(t, m, "o/r", "reader", "reader-1")
		time.Sleep(reuseFor - time.Second)
		wantToken(t, m, "o/r", "reader", "reader-1")
		time.Sleep(time.Second)
		wantToken(t, m, "o/r", "reader", "reader-2")
	})
}

func TestCachedMinterDiscard(t *testing.T) {
	m := &CachedMinter{Minter: &countingMinter{}}
	wantToken(t, m, "o/r", "reader", "reader-1")
	wantToken(t, m, "o/r", "writer", "writer-2")
	m.Discard("reader-1")
	wantToken(t, m, "o/r", "reader", "reader-3")
	wantToken(t, m, "o/r", "writer", "writer-2")

	m.Discard("reader-1")
	wantToken(t, m, "o/r", "reader", "reader-3")
}

func TestCachedMinterErrors(t *testing.T) {
	inner := &countingMinter{err: errors.New("octo-sts 403")}
	m := &CachedMinter{Minter: inner}
	if _, err := m.Token(context.Background(), TokenRequest{Repo: "o/r", Identity: "reader"}); !errors.Is(err, inner.err) {
		t.Fatalf("Token() error = %v, want %v", err, inner.err)
	}
	inner.err = nil
	wantToken(t, m, "o/r", "reader", "reader-1")
	if _, err := m.Token(context.Background(), TokenRequest{Repo: "o/", Identity: "reader"}); err == nil {
		t.Fatal("Token(o/) error = nil, want an invalid repo error")
	}
}

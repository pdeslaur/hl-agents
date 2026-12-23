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

func (m *countingMinter) Token(_ context.Context, _, identity string) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.minted++
	return fmt.Sprintf("%s-%d", identity, m.minted), nil
}

func wantToken(t *testing.T, m Minter, repo, identity, want string) {
	t.Helper()
	got, err := m.Token(context.Background(), repo, identity)
	if err != nil {
		t.Fatalf("Token(%s, %s) error = %v", repo, identity, err)
	}
	if got != want {
		t.Fatalf("Token(%s, %s) = %q, want %q", repo, identity, got, want)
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
	if _, err := m.Token(context.Background(), "o/r", "reader"); !errors.Is(err, inner.err) {
		t.Fatalf("Token() error = %v, want %v", err, inner.err)
	}
	inner.err = nil
	wantToken(t, m, "o/r", "reader", "reader-1")
	if _, err := m.Token(context.Background(), "o/", "reader"); err == nil {
		t.Fatal("Token(o/) error = nil, want an invalid repo error")
	}
}

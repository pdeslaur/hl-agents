package githubauth

import (
	"context"
	"maps"
	"sync"
	"time"
)

// reuseFor is how long a token is reused. GitHub App installation tokens last
// an hour, and octo-sts doesn't say when one expires.
const reuseFor = 50 * time.Minute

// CachedMinter reuses the tokens of Minter until they're about to expire. When
// GitHub answers a token with 401, pass it to Discard.
type CachedMinter struct {
	Minter Minter

	mu     sync.Mutex
	tokens map[tokenKey]cachedToken
}

type tokenKey struct{ agent, owner, identity string }

type cachedToken struct {
	token    string
	mintedAt time.Time
}

// Token returns a token for req's agent, repository owner and identity, and
// mints one when there's none to reuse.
func (m *CachedMinter) Token(ctx context.Context, req TokenRequest) (string, error) {
	owner, err := repoOwner(req.Repo)
	if err != nil {
		return "", err
	}
	key := tokenKey{agent: req.Agent, owner: owner, identity: req.Identity}

	// Held while minting, so that concurrent callers share one token.
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tokens[key]; ok && time.Since(t.mintedAt) < reuseFor {
		return t.token, nil
	}
	mintedAt := time.Now()
	token, err := m.Minter.Token(ctx, req)
	if err != nil {
		return "", err
	}
	if m.tokens == nil {
		m.tokens = map[tokenKey]cachedToken{}
	}
	m.tokens[key] = cachedToken{token: token, mintedAt: mintedAt}
	return token, nil
}

// Discard stops reusing token. A newer token for the same agent, owner and
// identity is kept.
func (m *CachedMinter) Discard(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.tokens, func(_ tokenKey, t cachedToken) bool { return t.token == token })
}

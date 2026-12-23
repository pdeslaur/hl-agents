package githubtest

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
)

// ETags adds ETags to a fake GitHub as the real one does: they depend on the token and the body, but not on Link, and
// a 304 has no Link.
type ETags struct {
	*GitHub
	// Charged counts the answers that use rate limit.
	Charged int
	// Refused is a token that gets a 401.
	Refused string
}

// HTTPClient returns a client whose requests all go to g, whatever their host.
func (g *ETags) HTTPClient() *http.Client {
	return &http.Client{Transport: Transport(g)}
}

// ServeHTTP answers one request.
func (g *ETags) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if g.Refused != "" && auth == "Bearer "+g.Refused {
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
	g.Charged++
	if link := rec.Header().Get("Link"); link != "" {
		w.Header().Set("Link", link)
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

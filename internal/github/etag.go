package github

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"time"
)

// tokenLifetime is how long a GitHub App installation token lasts.
const tokenLifetime = time.Hour

// rememberedHeader marks an answer that ETagTransport remembered.
const rememberedHeader = "X-Hl-Agents-Remembered"

// ETagTransport remembers GitHub's answers to GET requests, so that reading
// something unchanged again with the same token uses no rate limit. Use one for
// all requests, as it holds the answers. The zero value is ready to use.
type ETagTransport struct {
	// Base sends the requests. It defaults to http.DefaultTransport.
	Base http.RoundTripper

	mu sync.Mutex
	// tokens is keyed by Authorization header, because GitHub's ETags depend on it.
	tokens map[string]*tokenAnswers
}

type tokenAnswers struct {
	since   time.Time
	answers map[answerKey]*answer
}

type answerKey struct{ url, accept string }

// answer is a 200 from GitHub. It never changes.
type answer struct {
	header http.Header
	body   []byte
}

// RoundTrip implements http.RoundTripper.
func (t *ETagTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	auth := req.Header.Get("Authorization")
	if auth == "" {
		return base.RoundTrip(req)
	}

	key := answerKey{url: req.URL.String(), accept: req.Header.Get("Accept")}
	var known *answer
	if req.Method == http.MethodGet {
		known = t.lookup(auth, key)
	}
	sent := req
	if known != nil {
		sent = req.Clone(req.Context())
		sent.Header.Set("If-None-Match", known.header.Get("ETag"))
	}
	resp, err := base.RoundTrip(sent)
	if err != nil {
		return nil, err
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		t.forget(auth)
	case resp.StatusCode == http.StatusNotModified && known != nil:
		resp.Body.Close()
		return known.response(req), nil
	case resp.StatusCode == http.StatusOK && req.Method == http.MethodGet && resp.Header.Get("ETag") != "":
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		t.remember(auth, key, &answer{header: resp.Header.Clone(), body: body})
		resp.Body = io.NopCloser(bytes.NewReader(body))
	}
	return resp, nil
}

func (t *ETagTransport) lookup(auth string, key answerKey) *answer {
	t.mu.Lock()
	defer t.mu.Unlock()
	if known := t.tokens[auth]; known != nil {
		return known.answers[key]
	}
	return nil
}

func (t *ETagTransport) remember(auth string, key answerKey, a *answer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	known := t.tokens[auth]
	if known == nil {
		t.forgetExpired()
		known = &tokenAnswers{since: time.Now(), answers: map[answerKey]*answer{}}
		if t.tokens == nil {
			t.tokens = map[string]*tokenAnswers{}
		}
		t.tokens[auth] = known
	}
	known.answers[key] = a
}

// forgetExpired drops the answers of tokens that no longer work. The caller
// holds t.mu.
func (t *ETagTransport) forgetExpired() {
	for auth, known := range t.tokens {
		if time.Since(known.since) >= tokenLifetime {
			delete(t.tokens, auth)
		}
	}
}

func (t *ETagTransport) forget(auth string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tokens, auth)
}

func (a *answer) response(req *http.Request) *http.Response {
	header := a.header.Clone()
	header.Set(rememberedHeader, "true")
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(a.body)),
		ContentLength: int64(len(a.body)),
		Request:       req,
	}
}

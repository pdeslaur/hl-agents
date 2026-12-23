// Package github is the one place that talks to GitHub's API. It has a method
// per operation, built on go-github, and returns small types of its own, so
// that no other package depends on the library. It only makes the calls: what
// needs work, whom to trust and what to write is up to its callers.
//
// GraphQL sends queries that have no method of their own.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultAPIURL = "https://api.github.com"

const (
	userAgent         = "hl-agents"
	defaultTimeout    = 15 * time.Second
	maxErrorBodyBytes = 1024
	maxResponseBytes  = 16 << 20
)

// ErrNotFound is matched by a REST StatusError whose status code is 404 or 410.
var ErrNotFound = errors.New("not found on github")

// StatusError is returned when GitHub responds with an unexpected HTTP status.
type StatusError struct {
	StatusCode int
	Status     string
	Body       string
	GraphQL    bool
}

// Error implements error.
func (e *StatusError) Error() string {
	if e.GraphQL {
		return fmt.Sprintf("github graphql %s: %s", e.Status, e.Body)
	}
	if e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusGone {
		return fmt.Sprintf("%s: %s", ErrNotFound, e.Status)
	}
	return fmt.Sprintf("github api %s: %s", e.Status, e.Body)
}

// Is reports whether target matches e. A 404 or 410 REST StatusError matches
// ErrNotFound.
func (e *StatusError) Is(target error) bool {
	return !e.GraphQL && target == ErrNotFound &&
		(e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusGone)
}

// Client calls GitHub's API. Every call takes the token to use. A zero Client
// uses https://api.github.com and a 15 second timeout.
type Client struct {
	APIURL     string
	HTTPClient *http.Client
}

// WithETags returns a client like c that remembers GitHub's answers with an
// ETagTransport of its own. Keep it, as it holds the answers.
func (c *Client) WithETags() *Client {
	h := *c.httpClient()
	h.Transport = &ETagTransport{Base: h.Transport}
	return &Client{APIURL: c.APIURL, HTTPClient: &h}
}

// GraphQL sends a GraphQL query to APIURL/graphql using token when non-empty.
// When out is non-nil and the response's data field is non-null, it is
// unmarshaled into out.
func (c *Client) GraphQL(ctx context.Context, token, query string, variables map[string]any, out any) error {
	payload := struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{
		Query:     query,
		Variables: variables,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/graphql"), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return &StatusError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Body:       strings.TrimSpace(string(msg)),
			GraphQL:    true,
		}
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&envelope); err != nil {
		return err
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, len(envelope.Errors))
		for i, e := range envelope.Errors {
			msgs[i] = e.Message
		}
		return fmt.Errorf("github graphql errors: %s", strings.Join(msgs, "; "))
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) url(path string) string {
	base := defaultAPIURL
	if c != nil {
		if trimmed := strings.TrimRight(c.APIURL, "/"); trimmed != "" {
			base = trimmed
		}
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: defaultTimeout}
}

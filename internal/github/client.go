// Package github sends REST and GraphQL requests to the GitHub API.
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

// DefaultAPIURL is the GitHub API base URL.
const DefaultAPIURL = "https://api.github.com"

const (
	defaultTimeout    = 15 * time.Second
	maxErrorBodyBytes = 1024
	maxDiscardBytes   = 1 << 20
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

// Client sends REST and GraphQL requests to GitHub. A zero Client uses
// DefaultAPIURL and a 15 second timeout.
type Client struct {
	APIURL     string
	HTTPClient *http.Client
}

// Do sends a REST request for path (relative to APIURL) using token when
// non-empty. When in is non-nil it is marshaled as JSON. When out is non-nil
// the JSON response body (up to 16 MiB) is decoded into it.
func (c *Client) Do(ctx context.Context, method, path, token string, in, out any) error {
	resp, err := c.send(ctx, method, path, token, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return &StatusError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Body:       strings.TrimSpace(string(msg)),
		}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscardBytes))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out)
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
	resp, err := c.send(ctx, http.MethodPost, "/graphql", token, payload)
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

func (c *Client) send(ctx context.Context, method, path, token string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hl-agents")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.httpClient().Do(req)
}

func (c *Client) url(path string) string {
	base := DefaultAPIURL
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

package githubauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSPIREMinterToken(t *testing.T) {
	var gotPath, gotAuth, gotScope, gotIdentity string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotScope = r.URL.Query().Get("scope")
			gotIdentity = r.URL.Query().Get("identity")
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"token":"ghs_test_token"}`)),
			}, nil
		}),
	}

	var gotAudience string
	minter := &SPIREMinter{
		STSURL:     "https://octo-sts.example",
		HTTPClient: client,
		FetchJWT: func(_ context.Context, audience string) (string, error) {
			gotAudience = audience
			return "eyJ.fake.svid", nil
		},
	}

	tok, err := minter.Token(context.Background(), "pdeslaur/hl-agents", "hl-agents")
	if err != nil {
		t.Fatalf("Token() error = %v", err)
	}
	if tok != "ghs_test_token" {
		t.Fatalf("Token() = %q, want ghs_test_token", tok)
	}
	if gotPath != "/sts/exchange" {
		t.Errorf("path = %q, want /sts/exchange", gotPath)
	}
	if gotAudience != DefaultAudience {
		t.Errorf("audience = %q, want %q", gotAudience, DefaultAudience)
	}
	if gotAuth != "Bearer eyJ.fake.svid" {
		t.Errorf("Authorization = %q, want Bearer eyJ.fake.svid", gotAuth)
	}
	if gotScope != "pdeslaur" {
		t.Errorf("scope = %q, want pdeslaur", gotScope)
	}
	if gotIdentity != "hl-agents" {
		t.Errorf("identity = %q, want hl-agents", gotIdentity)
	}
}

func TestSPIREMinterErrors(t *testing.T) {
	t.Run("invalid repo", func(t *testing.T) {
		m := &SPIREMinter{}
		if _, err := m.Token(context.Background(), "not-a-repo", "hl-agents"); err == nil {
			t.Fatal("expected error for invalid repo")
		}
	})

	t.Run("empty identity", func(t *testing.T) {
		m := &SPIREMinter{}
		if _, err := m.Token(context.Background(), "pdeslaur/hl-agents", ""); err == nil {
			t.Fatal("expected error for empty identity")
		}
	})

	t.Run("svid fetch error", func(t *testing.T) {
		m := &SPIREMinter{
			FetchJWT: func(context.Context, string) (string, error) {
				return "", errors.New("socket unavailable")
			},
		}
		_, err := m.Token(context.Background(), "pdeslaur/hl-agents", "hl-agents")
		if err == nil || !strings.Contains(err.Error(), "socket unavailable") {
			t.Fatalf("expected svid error, got %v", err)
		}
	})

	t.Run("non-200 exchange", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusForbidden,
						Status:     "403 Forbidden",
						Body:       io.NopCloser(strings.NewReader("policy rejected")),
					}, nil
				}),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		_, err := m.Token(context.Background(), "pdeslaur/hl-agents", "hl-agents")
		if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "policy rejected") {
			t.Fatalf("expected 403 error, got %v", err)
		}
	})

	t.Run("empty token in response", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Status:     "200 OK",
						Body:       io.NopCloser(strings.NewReader(`{}`)),
					}, nil
				}),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		if _, err := m.Token(context.Background(), "pdeslaur/hl-agents", "hl-agents"); err == nil {
			t.Fatal("expected error for empty token")
		}
	})
}

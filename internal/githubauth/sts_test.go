package githubauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

func TestSPIREMinterToken(t *testing.T) {
	var gotPath, gotAuth, gotScope, gotIdentity string
	client := &http.Client{
		Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotScope = r.URL.Query().Get("scope")
			gotIdentity = r.URL.Query().Get("identity")
			_, _ = io.WriteString(w, `{"token":"ghs_test_token"}`)
		})),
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

	tok, err := minter.Token(context.Background(), TokenRequest{Agent: "claude", Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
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
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "not-a-repo", Identity: "hl-agents"}); err == nil {
			t.Fatal("expected error for invalid repo")
		}
	})

	t.Run("empty identity", func(t *testing.T) {
		m := &SPIREMinter{}
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: ""}); err == nil {
			t.Fatal("expected error for empty identity")
		}
	})

	t.Run("svid fetch error", func(t *testing.T) {
		m := &SPIREMinter{
			FetchJWT: func(context.Context, string) (string, error) {
				return "", errors.New("socket unavailable")
			},
		}
		_, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
		if err == nil || !strings.Contains(err.Error(), "socket unavailable") {
			t.Fatalf("expected svid error, got %v", err)
		}
	})

	t.Run("non-200 exchange", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "policy rejected")
				})),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		_, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
		if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "policy rejected") {
			t.Fatalf("expected 403 error, got %v", err)
		}
	})

	t.Run("empty token in response", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, `{}`)
				})),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"}); err == nil {
			t.Fatal("expected error for empty token")
		}
	})
}

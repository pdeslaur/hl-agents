package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

func TestEnsureLabel422(t *testing.T) {
	newClient := func(postBody string) *Client {
		return newTestClient("https://api.github.test", func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/repos/o/r/labels/hl:auditor:pkg%2Fa":
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			case r.Method == http.MethodPost && r.URL.EscapedPath() == "/repos/o/r/labels":
				http.Error(w, postBody, http.StatusUnprocessableEntity)
			default:
				http.Error(w, "unexpected request", http.StatusInternalServerError)
			}
		})
	}

	t.Run("already_exists is not an error", func(t *testing.T) {
		gh := newClient(`{"message":"Validation Failed","errors":[{"resource":"Label","code":"already_exists","field":"name"}]}`)
		if err := gh.EnsureLabel(context.Background(), "tok", "o/r", "hl:auditor:pkg/a", "0e8a16", "Managed"); err != nil {
			t.Fatalf("EnsureLabel() err = %v, want nil", err)
		}
	})

	t.Run("other 422 returns error", func(t *testing.T) {
		gh := newClient(`{"message":"Validation Failed","errors":[{"resource":"Label","code":"invalid","field":"color"}]}`)
		err := gh.EnsureLabel(context.Background(), "tok", "o/r", "hl:auditor:pkg/a", "not-a-color", "Managed")
		if err == nil {
			t.Fatal("EnsureLabel() err = nil, want error")
		}
		var statusErr *StatusError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("EnsureLabel() err = %v, want *StatusError with status 422", err)
		}
	})
}

func TestEnsureLabel(t *testing.T) {
	t.Run("exists", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("request = %s %s, want only a GET", r.Method, r.URL)
			}
			_, _ = w.Write([]byte(`{"name":"audit"}`))
		})
		if err := c.EnsureLabel(context.Background(), "tok", "o/r", "audit", "0e8a16", "Managed"); err != nil {
			t.Fatalf("EnsureLabel() err = %v", err)
		}
	})

	t.Run("created", func(t *testing.T) {
		var got map[string]string
		c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				http.Error(w, "missing", http.StatusNotFound)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		})
		if err := c.EnsureLabel(context.Background(), "tok", "o/r", "audit", "0e8a16", "Managed"); err != nil {
			t.Fatalf("EnsureLabel() err = %v", err)
		}
		if got["name"] != "audit" || got["color"] != "0e8a16" || got["description"] != "Managed" {
			t.Errorf("created label = %v", got)
		}
	})

	t.Run("check fails", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("request = %s %s, want only a GET", r.Method, r.URL)
			}
			http.Error(w, "bad gateway", http.StatusBadGateway)
		})
		if err := c.EnsureLabel(context.Background(), "tok", "o/r", "audit", "", ""); err == nil {
			t.Fatal("EnsureLabel() err = nil, want error")
		}
	})
}

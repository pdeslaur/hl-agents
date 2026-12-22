package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// handlerTransport serves requests with an http.Handler via httptest.ResponseRecorder,
// without opening a network socket.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func newTestClient(apiURL string, h http.HandlerFunc) *Client {
	return &Client{
		APIURL:     apiURL,
		HTTPClient: &http.Client{Transport: handlerTransport{h}},
	}
}

func TestClientHeaders(t *testing.T) {
	var gotRequests []http.Header
	var gotURLs []string
	var gotBody map[string]any
	c := newTestClient("https://api.example/", func(w http.ResponseWriter, r *http.Request) {
		gotRequests = append(gotRequests, r.Header.Clone())
		gotURLs = append(gotURLs, r.URL.String())
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		_, _ = w.Write([]byte(`{"default_branch":"main","number":1}`))
	})

	branch, err := c.GetDefaultBranch(context.Background(), "", "o/r")
	if err != nil {
		t.Fatalf("GetDefaultBranch() error = %v", err)
	}
	if branch != "main" {
		t.Fatalf("GetDefaultBranch() = %q, want main", branch)
	}
	if _, err := c.CreateIssue(context.Background(), "secret-tok", "o/r", "hi", "", nil); err != nil {
		t.Fatalf("CreateIssue() error = %v", err)
	}
	if gotBody["title"] != "hi" {
		t.Errorf("POST body = %v, want title=hi", gotBody)
	}

	if len(gotRequests) != 2 {
		t.Fatalf("requests = %d, want 2", len(gotRequests))
	}
	if gotURLs[0] != "https://api.example/repos/o/r" || gotURLs[1] != "https://api.example/repos/o/r/issues" {
		t.Errorf("URLs = %v", gotURLs)
	}

	getHdr := gotRequests[0]
	// go-github adds a preview media type for some operations.
	if !strings.HasPrefix(getHdr.Get("Accept"), "application/vnd.github.") {
		t.Errorf("GET Accept = %q", getHdr.Get("Accept"))
	}
	if getHdr.Get("User-Agent") != "hl-agents" {
		t.Errorf("GET User-Agent = %q", getHdr.Get("User-Agent"))
	}
	if getHdr.Get("Authorization") != "" {
		t.Errorf("GET Authorization = %q, want empty", getHdr.Get("Authorization"))
	}
	if getHdr.Get("Content-Type") != "" {
		t.Errorf("GET Content-Type = %q, want empty", getHdr.Get("Content-Type"))
	}

	postHdr := gotRequests[1]
	if postHdr.Get("Accept") != "application/vnd.github.v3+json" {
		t.Errorf("POST Accept = %q", postHdr.Get("Accept"))
	}
	if postHdr.Get("User-Agent") != "hl-agents" {
		t.Errorf("POST User-Agent = %q", postHdr.Get("User-Agent"))
	}
	if postHdr.Get("Authorization") != "Bearer secret-tok" {
		t.Errorf("POST Authorization = %q", postHdr.Get("Authorization"))
	}
	if postHdr.Get("Content-Type") != "application/json" {
		t.Errorf("POST Content-Type = %q", postHdr.Get("Content-Type"))
	}
}

func TestClientNotFound(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "missing resource", code)
			})

			err := operations["GetIssue"](context.Background(), c, "tok")
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
			var statusErr *StatusError
			if !errors.As(err, &statusErr) {
				t.Fatalf("err = %T, want *StatusError", err)
			}
			if statusErr.StatusCode != code {
				t.Errorf("StatusCode = %d, want %d", statusErr.StatusCode, code)
			}
			if statusErr.Body != "missing resource" {
				t.Errorf("Body = %q, want %q", statusErr.Body, "missing resource")
			}
			wantMsg := "not found on github: " + statusErr.Status
			if statusErr.Error() != wantMsg {
				t.Errorf("Error() = %q, want %q", statusErr.Error(), wantMsg)
			}
		})
	}
}

func TestClientOtherErrors(t *testing.T) {
	t.Run("status and body", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`  {"message":"already_exists"}  `))
		})

		err := operations["CreateIssue"](context.Background(), c, "tok")
		if errors.Is(err, ErrNotFound) {
			t.Fatalf("422 matched ErrNotFound: %v", err)
		}
		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("err = %T, want *StatusError", err)
		}
		if statusErr.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("StatusCode = %d, want 422", statusErr.StatusCode)
		}
		if statusErr.Body != `{"message":"already_exists"}` {
			t.Errorf("Body = %q", statusErr.Body)
		}
		if got, want := statusErr.Error(), `github api 422 Unprocessable Entity: {"message":"already_exists"}`; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})

	t.Run("long error body truncated", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
		})

		err := operations["GetDefaultBranch"](context.Background(), c, "tok")
		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("err = %T, want *StatusError", err)
		}
		if len(statusErr.Body) != maxErrorBodyBytes {
			t.Errorf("len(Body) = %d, want %d", len(statusErr.Body), maxErrorBodyBytes)
		}
	})
}

func TestClientEmptyBody(t *testing.T) {
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	if err := c.CloseIssue(context.Background(), "tok", "o/r", 7); err != nil {
		t.Fatalf("CloseIssue() with 204 = %v, want nil", err)
	}
	if _, err := c.GetIssue(context.Background(), "tok", "o/r", 7); err == nil {
		t.Fatal("GetIssue() with an empty body succeeded, want error")
	}
}

func TestClientGraphQL(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var gotAuth, gotContentType, gotAccept, gotUserAgent string
		var gotPayload struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
				t.Errorf("request = %s %s, want POST /graphql", r.Method, r.URL.Path)
			}
			gotAuth = r.Header.Get("Authorization")
			gotContentType = r.Header.Get("Content-Type")
			gotAccept = r.Header.Get("Accept")
			gotUserAgent = r.Header.Get("User-Agent")
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"octocat"}}}`))
		})

		var out struct {
			Viewer struct {
				Login string `json:"login"`
			} `json:"viewer"`
		}
		err := c.GraphQL(context.Background(), "tok", "query($n: Int!) { viewer { login } }", map[string]any{"n": 1}, &out)
		if err != nil {
			t.Fatalf("GraphQL() error = %v", err)
		}
		if out.Viewer.Login != "octocat" {
			t.Errorf("Viewer.Login = %q, want octocat", out.Viewer.Login)
		}
		if gotAuth != "Bearer tok" || gotContentType != "application/json" {
			t.Errorf("headers = auth:%q content-type:%q", gotAuth, gotContentType)
		}
		if gotAccept != "application/vnd.github+json" || gotUserAgent != "hl-agents" {
			t.Errorf("headers = accept:%q user-agent:%q", gotAccept, gotUserAgent)
		}
		if gotPayload.Query != "query($n: Int!) { viewer { login } }" || gotPayload.Variables["n"] != float64(1) {
			t.Errorf("payload = %+v", gotPayload)
		}
	})

	t.Run("graphql errors", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"bad query"},{"message":"forbidden"}]}`))
		})

		err := c.GraphQL(context.Background(), "tok", "{ bad }", nil, nil)
		if err == nil {
			t.Fatal("GraphQL() = nil, want error")
		}
		if got, want := err.Error(), "github graphql errors: bad query; forbidden"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})

	t.Run("http status error", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		})

		err := c.GraphQL(context.Background(), "tok", "{ viewer { login } }", nil, nil)
		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("GraphQL() err = %T, want *StatusError", err)
		}
		if statusErr.StatusCode != http.StatusBadGateway || !statusErr.GraphQL {
			t.Errorf("statusErr = %+v", statusErr)
		}
		if got, want := err.Error(), "github graphql 502 Bad Gateway: bad gateway"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})

	t.Run("null data", func(t *testing.T) {
		c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":null}`))
		})

		var out map[string]any
		if err := c.GraphQL(context.Background(), "tok", "{ viewer { login } }", nil, &out); err != nil {
			t.Fatalf("GraphQL() error = %v", err)
		}
		if out != nil {
			t.Errorf("out = %v, want nil", out)
		}
	})
}

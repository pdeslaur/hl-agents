package githubreviews

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func newTestGitHub(h http.HandlerFunc) *GitHub {
	return &GitHub{
		Client: &github.Client{
			APIURL:     "https://api.example",
			HTTPClient: &http.Client{Transport: handlerTransport{h}},
		},
	}
}

func TestGitHub_CreateAndUpdateCheckRun(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	var gotCreate CreateCheckRequest
	var gotUpdate UpdateCheckRequest

	gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/check-runs":
			if err := json.NewDecoder(r.Body).Decode(&gotCreate); err != nil {
				t.Errorf("decode create: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(CheckRun{ID: 123, HTMLURL: "https://github.com/org/repo/runs/123"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/org/repo/check-runs/123":
			if err := json.NewDecoder(r.Body).Decode(&gotUpdate); err != nil {
				t.Errorf("decode update: %v", err)
			}
			_ = json.NewEncoder(w).Encode(CheckRun{ID: 123, HTMLURL: "https://github.com/org/repo/runs/123"})
		default:
			http.NotFound(w, r)
		}
	})

	cr, err := gh.CreateCheckRun(context.Background(), "tok-1", "org/repo", CreateCheckRequest{
		Name:    "agent-review",
		HeadSHA: "abc123",
		Status:  StatusInProgress,
	})
	if err != nil {
		t.Fatalf("CreateCheckRun() err = %v", err)
	}
	if cr.ID != 123 || cr.HTMLURL != "https://github.com/org/repo/runs/123" {
		t.Fatalf("CreateCheckRun() = %+v", cr)
	}
	if gotMethod != http.MethodPost || gotPath != "/repos/org/repo/check-runs" || gotAuth != "Bearer tok-1" {
		t.Fatalf("request = %s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if gotCreate.Name != "agent-review" || gotCreate.HeadSHA != "abc123" || gotCreate.Status != StatusInProgress {
		t.Fatalf("create body = %+v", gotCreate)
	}

	cr, err = gh.UpdateCheckRun(context.Background(), "tok-2", "org/repo", 123, UpdateCheckRequest{
		Status:     StatusCompleted,
		Conclusion: ConclusionSuccess,
		Output: &CheckOutput{
			Title:   "Review passed: no findings",
			Summary: "No findings.",
		},
	})
	if err != nil {
		t.Fatalf("UpdateCheckRun() err = %v", err)
	}
	if cr.ID != 123 {
		t.Fatalf("UpdateCheckRun() = %+v", cr)
	}
	if gotMethod != http.MethodPatch || gotPath != "/repos/org/repo/check-runs/123" || gotAuth != "Bearer tok-2" {
		t.Fatalf("request = %s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if gotUpdate.Conclusion != ConclusionSuccess || gotUpdate.Output == nil || gotUpdate.Output.Title != "Review passed: no findings" {
		t.Fatalf("update body = %+v", gotUpdate)
	}
}

func TestGitHub_ListPRChangedLines(t *testing.T) {
	gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/repo/pulls/7/files" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]string{
			{
				"filename": "internal/a.go",
				"patch":    "@@ -1,2 +1,3 @@\n line1\n+added2\n line3",
			},
			{
				"filename": "assets/logo.png",
				"patch":    "",
			},
		})
	})

	changed, err := gh.ListPRChangedLines(context.Background(), "tok", "org/repo", 7)
	if err != nil {
		t.Fatalf("ListPRChangedLines() err = %v", err)
	}
	if !changed.Contains("internal/a.go", 2) {
		t.Fatalf("expected internal/a.go:2 in %+v", changed)
	}
	if changed.Contains("internal/a.go", 1) || changed.Contains("assets/logo.png", 1) {
		t.Fatalf("unexpected unchanged line in %+v", changed)
	}
}

func TestPublish(t *testing.T) {
	fixedTime := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
	changed := ChangedLines{"pkg/a.go": {15: {}}}

	t.Run("creates completed failure check", func(t *testing.T) {
		var gotReq CreateCheckRequest
		gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/repos/org/repo/check-runs" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(CheckRun{ID: 42, HTMLURL: "https://github.com/org/repo/runs/42"})
		})

		dir := writeReviewFile(t, []byte(`{
			"summary": "Found a race condition.",
			"findings": [
				{
					"title": "Data race on map",
					"body": "Guard access to cache with mu.Lock().",
					"path": "pkg/a.go",
					"line": 15,
					"blocking": true
				}
			]
		}`))

		cr, chk, err := Publish(context.Background(), gh, PublishOptions{
			Token:   "host-tok",
			Repo:    "org/repo",
			Name:    "reviewer",
			HeadSHA: "deadbeef",
			Dir:     dir,
			Secret:  "guest-tok",
			Changed: changed,
			Now:     func() time.Time { return fixedTime },
		})
		if err != nil {
			t.Fatalf("Publish() err = %v", err)
		}
		if cr.ID != 42 || chk.Conclusion != ConclusionFailure {
			t.Fatalf("Publish() = %+v, %+v", cr, chk)
		}
		if gotReq.Name != "reviewer" || gotReq.HeadSHA != "deadbeef" || gotReq.Conclusion != ConclusionFailure {
			t.Fatalf("gotReq = %+v", gotReq)
		}
		if gotReq.CompletedAt != "2026-12-22T01:00:00Z" {
			t.Fatalf("CompletedAt = %q", gotReq.CompletedAt)
		}
		if gotReq.Output == nil || len(gotReq.Output.Annotations) != 1 {
			t.Fatalf("Output = %+v", gotReq.Output)
		}
	})

	t.Run("updates existing check run to neutral when secret leaked", func(t *testing.T) {
		const secret = "ghs_secret_token_999"
		var gotReq UpdateCheckRequest
		gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch || r.URL.Path != "/repos/org/repo/check-runs/77" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			_ = json.NewEncoder(w).Encode(CheckRun{ID: 77, HTMLURL: "https://github.com/org/repo/runs/77"})
		})

		dir := writeReviewFile(t, []byte(`{"findings": [{"title": "t", "body": "leaked `+secret+`"}]}`))

		cr, chk, err := Publish(context.Background(), gh, PublishOptions{
			Token:      "host-tok",
			Repo:       "org/repo",
			Name:       "reviewer",
			CheckRunID: 77,
			Dir:        dir,
			Secret:     secret,
			Changed:    changed,
			Now:        func() time.Time { return fixedTime },
		})
		if err != nil {
			t.Fatalf("Publish() err = %v", err)
		}
		if cr.ID != 77 || chk.Conclusion != ConclusionNeutral {
			t.Fatalf("Publish() = %+v, %+v", cr, chk)
		}
		if gotReq.Conclusion != ConclusionNeutral || gotReq.Output == nil {
			t.Fatalf("gotReq = %+v", gotReq)
		}
		if strings.Contains(gotReq.Output.Summary, secret) || strings.Contains(gotReq.Output.Text, secret) {
			t.Fatalf("check output leaked secret: %+v", gotReq.Output)
		}
	})
}

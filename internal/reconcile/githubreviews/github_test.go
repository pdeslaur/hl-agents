package githubreviews

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
)

func newTestGitHub(h http.HandlerFunc) *github.Client {
	return &github.Client{
		APIURL:     "https://api.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(h)},
	}
}

// checkRunRequest is the part of a check run request that the tests read.
type checkRunRequest struct {
	Name        string `json:"name"`
	HeadSHA     string `json:"head_sha"`
	Conclusion  string `json:"conclusion"`
	CompletedAt string `json:"completed_at"`
	Output      *struct {
		Summary     string            `json:"summary"`
		Text        string            `json:"text"`
		Annotations []json.RawMessage `json:"annotations"`
	} `json:"output"`
}

func TestListChangedLines(t *testing.T) {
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

	changed, err := ListChangedLines(context.Background(), gh, "tok", "org/repo", 7)
	if err != nil {
		t.Fatalf("ListChangedLines() err = %v", err)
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
		var gotReq checkRunRequest
		gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/repos/org/repo/check-runs" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "html_url": "https://github.com/org/repo/runs/42"})
		})

		dir := t.TempDir()
		writeReview(t, dir, `{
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
		}`)

		res, readErr := reportreview.ReadFile(dir, "guest-tok")
		chk := BuildCheck(res, readErr, changed)
		cr, err := Publish(context.Background(), gh, PublishOptions{
			Token:   "host-tok",
			Repo:    "org/repo",
			Name:    "reviewer",
			HeadSHA: "deadbeef",
			Check:   chk,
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
		var gotReq checkRunRequest
		gh := newTestGitHub(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch || r.URL.Path != "/repos/org/repo/check-runs/77" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "html_url": "https://github.com/org/repo/runs/77"})
		})

		dir := t.TempDir()
		writeReview(t, dir, `{"findings": [{"title": "t", "body": "leaked `+secret+`"}]}`)

		res, readErr := reportreview.ReadFile(dir, secret)
		chk := BuildCheck(res, readErr, changed)
		cr, err := Publish(context.Background(), gh, PublishOptions{
			Token:      "host-tok",
			Repo:       "org/repo",
			Name:       "reviewer",
			CheckRunID: 77,
			Check:      chk,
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

package github

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestCheckRunWrites(t *testing.T) {
	var method, auth string
	var body map[string]any
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		method, auth, body = r.Method+" "+r.URL.Path, r.Header.Get("Authorization"), nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"id":123,"html_url":"https://github.com/org/repo/runs/123"}`))
	})
	ctx := context.Background()
	want := CheckRun{ID: 123, HTMLURL: "https://github.com/org/repo/runs/123"}
	check := func(wantMethod, wantAuth string, wantBody map[string]any) {
		t.Helper()
		if method != wantMethod || auth != wantAuth || !reflect.DeepEqual(body, wantBody) {
			t.Errorf("request = %s auth=%q %v, want %s auth=%q %v", method, auth, body, wantMethod, wantAuth, wantBody)
		}
	}

	got, err := c.CreateCheckRun(ctx, "tok-1", "org/repo", "abc123", CheckRunRequest{Name: "agent-review", Status: "in_progress"})
	if err != nil || got != want {
		t.Fatalf("CreateCheckRun() = %+v, %v, want %+v", got, err, want)
	}
	check("POST /repos/org/repo/check-runs", "Bearer tok-1",
		map[string]any{"name": "agent-review", "head_sha": "abc123", "status": "in_progress"})

	got, err = c.UpdateCheckRun(ctx, "tok-2", "org/repo", 123, CheckRunRequest{
		Name:        "agent-review",
		Status:      "completed",
		Conclusion:  "success",
		CompletedAt: time.Date(2026, 12, 22, 2, 0, 0, 5, time.FixedZone("CET", 3600)),
		Output: &CheckOutput{
			Title:       "Review passed: no findings",
			Annotations: []CheckAnnotation{{Path: "a.go", StartLine: 1, EndLine: 2, AnnotationLevel: "notice", Message: "m"}},
		},
	})
	if err != nil || got != want {
		t.Fatalf("UpdateCheckRun() = %+v, %v, want %+v", got, err, want)
	}
	check("PATCH /repos/org/repo/check-runs/123", "Bearer tok-2", map[string]any{
		"name":         "agent-review",
		"status":       "completed",
		"conclusion":   "success",
		"completed_at": "2026-12-22T01:00:00Z",
		"output": map[string]any{
			"title":   "Review passed: no findings",
			"summary": "",
			"annotations": []any{map[string]any{
				"path": "a.go", "start_line": 1.0, "end_line": 2.0, "annotation_level": "notice", "message": "m",
			}},
		},
	})
}

func TestCheckRunWritesRefuseMissingFields(t *testing.T) {
	c := newTestClient("https://api.example", func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	})
	ctx := context.Background()
	named := CheckRunRequest{Name: "review"}
	if _, err := c.CreateCheckRun(ctx, "tok", "o/r", "abc", CheckRunRequest{}); err == nil {
		t.Error("CreateCheckRun() without a name: err = nil, want error")
	}
	if _, err := c.CreateCheckRun(ctx, "tok", "o/r", "", named); err == nil {
		t.Error("CreateCheckRun() without a commit: err = nil, want error")
	}
	if _, err := c.UpdateCheckRun(ctx, "tok", "o/r", 7, CheckRunRequest{}); err == nil {
		t.Error("UpdateCheckRun() without a name: err = nil, want error")
	}
	if _, err := c.UpdateCheckRun(ctx, "tok", "o/r", 0, named); err == nil {
		t.Error("UpdateCheckRun() without an id: err = nil, want error")
	}
}

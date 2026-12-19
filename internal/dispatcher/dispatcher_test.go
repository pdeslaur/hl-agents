package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type fakeRunner struct {
	lastReq runner.RunRequest
	result  runner.RunResult
	err     error
}

func (f *fakeRunner) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	f.lastReq = req
	return f.result, f.err
}

func TestDispatchQuotaAndValidation(t *testing.T) {
	dir := t.TempDir()
	qs, err := quota.Open(filepath.Join(dir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: 0},
	}

	srv := &Server{
		Config: fleet.Config{
			Host:      "mini01",
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   filepath.Join(dir, "work"),
			Agents: map[string]fleet.Agent{
				"sweeper": {
					Image:    "ghcr.io/pdeslaur/agent-claude:latest",
					Command:  []string{"claude"},
					Repos:    []string{"pdeslaur/homelab"},
					TTL:      "10m",
					DailyCap: 1,
					KeepOpen: true,
				},
			},
		},
		Runner: fr,
		Quotas: qs,
	}
	h := srv.Handler(context.Background())

	// Disallowed repo returns 400.
	body, _ := json.Marshal(DispatchRequest{Agent: "sweeper", Repo: "other/repo"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disallowed repo status = %d, want 400", rec.Code)
	}

	// First valid run succeeds and sets per-agent ProxyURL.
	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-1"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("first run status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if fr.lastReq.ProxyURL != "http://sweeper:x@hl-agents-proxy:3128" {
		t.Errorf("ProxyURL = %q", fr.lastReq.ProxyURL)
	}

	// Second run hits dailyCap=1 and returns 429.
	body, _ = json.Marshal(DispatchRequest{Agent: "sweeper", Label: "sweep-2"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewReader(body)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second run status = %d, want 429", rec.Code)
	}

	// GET /runs returns the recorded run.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/runs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs status = %d", rec.Code)
	}
	var runs []RunRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil || len(runs) != 1 || runs[0].Status != "succeeded" {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
}

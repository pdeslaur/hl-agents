package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// table returns the fields of each line that cmd prints when hl-agentd answers with body.
func table(t *testing.T, cmd func(*http.Client) error, body string) [][]string {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdout := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = stdout }()
	client := &http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	})}}
	if err := cmd(client); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for line := range strings.Lines(string(raw)) {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

func checkColumns(t *testing.T, rows [][]string, want ...string) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("rows = %q, want %d", rows, len(want))
	}
	for i, row := range rows {
		if got := strings.Join(row[:len(strings.Fields(want[i]))], " "); got != want[i] {
			t.Errorf("row %d starts with %q, want %q", i, got, want[i])
		}
	}
}

func TestRunsShowCLI(t *testing.T) {
	rows := table(t, cmdRuns, `[
		{"label": "issue-12", "agent": "worker", "cli": "agy", "model": "gemini-4-neon-medium", "status": "running"},
		{"label": "issue-11", "agent": "worker", "status": "running"}
	]`)
	checkColumns(t, rows,
		"LABEL AGENT CLI MODEL REPO STATUS",
		"issue-12 worker agy gemini-4-neon-medium - running",
		"issue-11 worker - - - running")
}

func TestAgentsShowEveryCLI(t *testing.T) {
	rows := table(t, cmdAgents, `{"worker": {"clis": [{"image": "a"}, {"image": "b", "cli": "agy", "model": "gemini-3-pro"}]}}`)
	checkColumns(t, rows,
		"AGENT CLI MODEL",
		"worker claude,agy -,gemini-3-pro")
}

func TestAgentsShowRateLimitUse(t *testing.T) {
	rows := table(t, cmdAgents, `{
		"limited": {"clis": [{"image": "a"}], "rateLimitUse": [{"limit": 3, "per": "1h", "used": 2}, {"limit": 10, "per": "24h", "used": 5}]},
		"unlimited": {"clis": [{"image": "a"}], "rateLimitUse": []}
	}`)
	checkColumns(t, rows,
		"AGENT CLI MODEL QUOTA RUNNING",
		"limited claude - 2/3 per 1h, 5/10 per 24h false",
		"unlimited claude - - false")
}

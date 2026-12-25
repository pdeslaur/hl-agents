package main

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

func TestEventSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "events.sock")
	// Left by an hl-agentd that was killed.
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := listenEvents(sock)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o666 {
		t.Errorf("socket mode = %o, want 666", got)
	}

	srv := newEventServer((&dispatcher.Server{}).EventHandler())
	if srv.ReadTimeout <= 0 {
		t.Error("the event server has no read timeout")
	}
	go srv.Serve(ln)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"specversion": "1.0", "id": "1", "source": "test", "type": "test.unknown"} {
		req.Header.Set("ce-"+name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status = %d, want 202", resp.StatusCode)
	}
}

func TestEventSocketNeedsItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	if ln, err := listenEvents(filepath.Join(dir, "events.sock")); err == nil {
		ln.Close()
		t.Error("listenEvents() succeeded without the folder, want an error")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("Stat(folder) error = %v, want that it doesn't exist", err)
	}
}

func TestLoadConfigLogsSkippedAgents(t *testing.T) {
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(fleetPath, []byte(`{"agents":{"good":{"clis":[{"image":"img"}],"rateLimits":[]},"bad":{"keepOpen":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var log bytes.Buffer
	ctx := clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&log, nil)))
	cfg, err := loadConfig(ctx, fleetPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if _, ok := cfg.Agents["good"]; !ok || len(cfg.Agents) != 1 {
		t.Errorf("agents = %v, want only good", cfg.Agents)
	}
	for _, want := range []string{"agent=bad", "apply it again"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log = %q, want it to contain %q", log.String(), want)
		}
	}
	if strings.Contains(log.String(), "agent=good") {
		t.Errorf("log = %q, want nothing about good", log.String())
	}
}

func TestLoadConfigLogsOutdatedAgents(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"fleet.json":           `{"agents":{"outdated":{"clis":[{"image":"img"}],"rateLimits":[]},"valid":{"clis":[{"image":"img"}],"rateLimits":[]}}}`,
		"agents/outdated.json": `{"image":"img","command":["claude"]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&log, nil)))

	cfg, err := loadConfig(ctx, fleetPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if _, ok := cfg.Agents["valid"]; !ok || len(cfg.Agents) != 1 {
		t.Errorf("Agents = %+v, want only valid", cfg.Agents)
	}
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "apply it again") || !strings.Contains(got, "agent=outdated") {
		t.Errorf("log = %q, want only that outdated has to be applied again", got)
	}
}

func TestOverviewCommand(t *testing.T) {
	got := overviewCommand("/srv/agents/bin", "/srv/agents/hl-agentd.sock")("example/app #118")
	want := []string{"/srv/agents/bin/hl-agentctl", "-sock", "/srv/agents/hl-agentd.sock", "watch", "example/app #118"}
	if !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q", got, want)
	}
}

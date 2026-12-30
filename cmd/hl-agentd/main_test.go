package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/modules/fleet"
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
	got := overviewCommand("/srv/agents/bin", "/srv/agents/hl-agentd.sock")("example/app")
	want := []string{"/srv/agents/bin/hl-agentctl", "-sock", "/srv/agents/hl-agentd.sock", "watch", "example/app"}
	if !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q", got, want)
	}
}

type configWatch struct {
	dir    string
	srv    *dispatcher.Server
	reload chan os.Signal
	log    bytes.Buffer
	stop   context.CancelFunc
	done   chan struct{}
}

// startConfigWatch runs watchConfigCh on a config with the agent "worker", and must be called in a synctest bubble.
func startConfigWatch(t *testing.T) *configWatch {
	t.Helper()
	w := &configWatch{dir: t.TempDir(), reload: make(chan os.Signal, 1), done: make(chan struct{})}
	if err := os.Mkdir(filepath.Join(w.dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Every load logs that skipped can't run.
	w.write(t, "fleet.json", `{"agents":{"skipped":{"keepOpen":true}}}`)
	w.write(t, "agents/worker.json", agentJSON("old"))
	fleetPath := filepath.Join(w.dir, "fleet.json")
	cfg, err := fleet.LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	w.srv = &dispatcher.Server{Config: cfg}

	ctx, cancel := context.WithCancel(clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&w.log, nil))))
	w.stop = cancel
	go func() {
		defer close(w.done)
		watchConfigCh(ctx, fleetPath, w.srv, w.reload)
	}()
	synctest.Wait()
	return w
}

func agentJSON(image string) string {
	return `{"clis":[{"image":"` + image + `"}],"rateLimits":[]}`
}

// write gives every file the same time, so polling only sees an edit that changes the file's size.
func (w *configWatch) write(t *testing.T, name, data string) {
	t.Helper()
	path := filepath.Join(w.dir, name)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func (w *configWatch) poll() {
	time.Sleep(5 * time.Second)
	synctest.Wait()
}

// wantAgents compares the image of each agent that the server lists.
func (w *configWatch) wantAgents(t *testing.T, want map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	w.srv.Handler(t.Context()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agents", nil))
	var agents map[string]dispatcher.AgentStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &agents); err != nil {
		t.Fatalf("GET /agents = %d %q: %v", rec.Code, rec.Body, err)
	}
	got := map[string]string{}
	for name, a := range agents {
		got[name] = a.CLIs[0].Image
	}
	if !maps.Equal(got, want) {
		t.Errorf("agents = %v, want %v", got, want)
	}
}

func TestWatchConfigPollsForChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startConfigWatch(t)

		w.write(t, "agents/added.json", agentJSON("added"))
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "old", "added": "added"})

		w.write(t, "agents/worker.json", agentJSON("changed"))
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "changed", "added": "added"})

		if err := os.Remove(filepath.Join(w.dir, "agents", "added.json")); err != nil {
			t.Fatal(err)
		}
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "changed"})
	})
}

func TestWatchConfigSkipsUnchangedConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startConfigWatch(t)
		w.poll()
		if got := w.log.String(); got != "" {
			t.Errorf("log before any change = %q, want nothing", got)
		}

		w.write(t, "agents/worker.json", agentJSON("changed"))
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "changed"})
		w.log.Reset()
		w.poll()
		if got := w.log.String(); got != "" {
			t.Errorf("log after the change was loaded = %q, want nothing", got)
		}
	})
}

func TestWatchConfigReloadsOnSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startConfigWatch(t)
		w.write(t, "agents/worker.json", agentJSON("new"))
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "old"}) // the edit looks unchanged

		w.reload <- syscall.SIGHUP
		synctest.Wait()
		w.wantAgents(t, map[string]string{"worker": "new"})
	})
}

func TestWatchConfigKeepsAgentsWhenLoadFails(t *testing.T) {
	tests := []struct {
		name     string
		breakCfg func(t *testing.T, w *configWatch)
	}{
		{"broken fleet.json", func(t *testing.T, w *configWatch) { w.write(t, "fleet.json", `{`) }},
		{"broken agent file", func(t *testing.T, w *configWatch) { w.write(t, "agents/worker.json", `{`) }},
		{"missing fleet.json", func(t *testing.T, w *configWatch) {
			if err := os.Remove(filepath.Join(w.dir, "fleet.json")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := startConfigWatch(t)
				tt.breakCfg(t, w)
				w.poll()
				if got := w.log.String(); !strings.Contains(got, "reload agent config failed") {
					t.Errorf("log = %q, want it to contain %q", got, "reload agent config failed")
				}
				w.wantAgents(t, map[string]string{"worker": "old"})
			})
		})
	}
}

func TestWatchConfigLoadsFixedConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startConfigWatch(t)
		fixed := agentJSON("fixed")
		// As long as fixed, so that only a retry of the failed load finds the fix.
		w.write(t, "agents/worker.json", strings.Repeat("{", len(fixed)))
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "old"})

		w.write(t, "agents/worker.json", fixed)
		w.poll()
		w.wantAgents(t, map[string]string{"worker": "fixed"})
	})
}

func TestWatchConfigStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startConfigWatch(t)
		w.stop()
		synctest.Wait()
		// Waiting on done would hang, because the ticker keeps the bubble's clock moving.
		select {
		case <-w.done:
		default:
			t.Error("still watching after its context was canceled, want it to stop")
		}
	})
}

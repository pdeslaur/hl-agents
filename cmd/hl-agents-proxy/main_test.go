package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/proxy"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyWatcherLoadsPerAgentAllowHosts(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	writeFile(t, fleetPath, `{"agents":{"fleet-agent":{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["github.com"]},"open":{"clis":[{"image":"img"}],"rateLimits":[]}}}`)
	writeFile(t, filepath.Join(dir, "agents", "solo.json"), `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["api.anthropic.com"]}`)

	h := proxy.NewHandler(proxy.Policy{})
	w := &policyWatcher{fleetPath: fleetPath, handler: h}
	if err := w.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	want := map[string][]string{
		"fleet-agent": {"github.com"},
		"solo":        {"api.anthropic.com"},
	}
	if got := h.Policy().AgentPolicies; !reflect.DeepEqual(got, want) {
		t.Errorf("AgentPolicies = %v, want %v", got, want)
	}
}

func TestPolicyWatcherEnforcesOutdatedAgents(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	writeFile(t, fleetPath, `{"agents":{
		"outdated-in-fleet":{"image":"img","command":["claude"],"allowHosts":["github.com"]},
		"outdated-alone":{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["fleet.example.com"]}
	}}`)
	writeFile(t, filepath.Join(dir, "agents", "outdated-alone.json"), `{"image":"img","command":["claude"],"allowHosts":["api.anthropic.com"]}`)
	writeFile(t, filepath.Join(dir, "agents", "valid.json"), `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["example.com"]}`)

	h := proxy.NewHandler(proxy.Policy{})
	w := &policyWatcher{fleetPath: fleetPath, handler: h}
	if err := w.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	want := map[string][]string{
		"outdated-in-fleet": {"github.com"},
		"outdated-alone":    {"api.anthropic.com"},
		"valid":             {"example.com"},
	}
	if got := h.Policy().AgentPolicies; !reflect.DeepEqual(got, want) {
		t.Errorf("AgentPolicies = %v, want %v", got, want)
	}
}

func TestPolicyWatcherReloadUpdatesAndKeepsLastValid(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	agentPath := filepath.Join(dir, "agents", "solo.json")
	writeFile(t, fleetPath, `{"agents":{}}`)
	writeFile(t, agentPath, `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["api.anthropic.com"]}`)

	h := proxy.NewHandler(proxy.Policy{})
	w := &policyWatcher{fleetPath: fleetPath, handler: h}
	if err := w.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}

	writeFile(t, agentPath, `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["github.com","api.github.com"]}`)
	if err := w.reload(); err != nil {
		t.Fatalf("reload after update: %v", err)
	}
	if got, want := h.Policy().AgentPolicies["solo"], []string{"github.com", "api.github.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("solo after update = %v, want %v", got, want)
	}

	writeFile(t, agentPath, `{not json`)
	if err := w.reload(); err == nil {
		t.Fatal("expected reload of invalid config to fail")
	}
	if got, want := h.Policy().AgentPolicies["solo"], []string{"github.com", "api.github.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("solo after failed reload = %v, want %v", got, want)
	}

	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	if err := w.reload(); err != nil {
		t.Fatalf("reload after removal: %v", err)
	}
	if _, ok := h.Policy().AgentPolicies["solo"]; ok {
		t.Errorf("solo still restricted after removal: %v", h.Policy().AgentPolicies)
	}
}

func TestPolicyWatcherEnforcesSkippedAgents(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	soloPath := filepath.Join(dir, "agents", "solo.json")
	writeFile(t, fleetPath, `{"agents":{
		"in-fleet":{"clis":[{"image":"img"}],"rateLimits":[],"keepOpen":true,"allowHosts":["github.com"]},
		"solo":{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["fleet.example.com"]}
	}}`)
	writeFile(t, soloPath, `{"clis":[{"image":"img"}],"rateLimits":[],"keepOpen":true,"allowHosts":["api.anthropic.com"]}`)
	writeFile(t, filepath.Join(dir, "agents", "valid.json"), `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["example.com"]}`)

	h := proxy.NewHandler(proxy.Policy{})
	w := &policyWatcher{fleetPath: fleetPath, handler: h}
	if err := w.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	want := map[string][]string{
		"in-fleet": {"github.com"},
		"solo":     {"api.anthropic.com"},
		"valid":    {"example.com"},
	}
	if got := h.Policy().AgentPolicies; !reflect.DeepEqual(got, want) {
		t.Errorf("AgentPolicies = %v, want %v", got, want)
	}

	writeFile(t, soloPath, `{"clis":[{"image":"img"}],"rateLimits":[],"keepOpen":true,"allowHosts":"api.anthropic.com"}`)
	if err := w.reload(); err == nil {
		t.Error("reload with allowHosts of the wrong type succeeded, want an error")
	}
	if got := h.Policy().AgentPolicies; !reflect.DeepEqual(got, want) {
		t.Errorf("AgentPolicies after failed reload = %v, want %v", got, want)
	}
}

type policyWatch struct {
	dir     string
	handler *proxy.Handler
	log     bytes.Buffer
	stop    context.CancelFunc
	done    chan struct{}
}

// startPolicyWatch runs a policyWatcher on a config with the agents "lead" and "solo", and must be called in a synctest bubble.
func startPolicyWatch(t *testing.T) *policyWatch {
	t.Helper()
	w := &policyWatch{dir: t.TempDir(), handler: proxy.NewHandler(proxy.Policy{}), done: make(chan struct{})}
	w.write(t, "fleet.json", `{"agents":{"lead":`+agentJSON("lead.example")+`}}`)
	w.write(t, "agents/solo.json", agentJSON("old.example"))
	watcher := &policyWatcher{fleetPath: filepath.Join(w.dir, "fleet.json"), handler: w.handler}
	if err := watcher.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}

	ctx, cancel := context.WithCancel(clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&w.log, nil))))
	w.stop = cancel
	go func() {
		defer close(w.done)
		watcher.run(ctx, reloadInterval)
	}()
	synctest.Wait()
	return w
}

func agentJSON(allowHost string) string {
	return `{"clis":[{"image":"img"}],"rateLimits":[],"allowHosts":["` + allowHost + `"]}`
}

// write gives every file the same time, so polling only sees an edit that changes the file's size.
func (w *policyWatch) write(t *testing.T, name, data string) {
	t.Helper()
	path := filepath.Join(w.dir, name)
	writeFile(t, path, data)
	mtime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func (w *policyWatch) remove(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(w.dir, name)); err != nil {
		t.Fatal(err)
	}
}

func (w *policyWatch) poll() {
	time.Sleep(5 * time.Second)
	synctest.Wait()
}

func (w *policyWatch) wantPolicies(t *testing.T, want map[string][]string) {
	t.Helper()
	if got := w.handler.Policy().AgentPolicies; !reflect.DeepEqual(got, want) {
		t.Errorf("AgentPolicies = %v, want %v", got, want)
	}
}

func TestPolicyWatcherPollsForChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startPolicyWatch(t)

		w.write(t, "agents/added.json", agentJSON("added.example"))
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"old.example"}, "added": {"added.example"}})

		w.write(t, "agents/solo.json", agentJSON("changed.example"))
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"changed.example"}, "added": {"added.example"}})

		w.remove(t, "agents/added.json")
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"changed.example"}})

		w.write(t, "fleet.json", `{"agents":{"lead":`+agentJSON("changed-lead.example")+`}}`)
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"changed-lead.example"}, "solo": {"changed.example"}})
	})
}

func TestPolicyWatcherSkipsUnchangedConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startPolicyWatch(t)
		w.poll()
		if got := w.log.String(); got != "" {
			t.Errorf("log before any change = %q, want nothing", got)
		}

		w.write(t, "agents/solo.json", agentJSON("changed.example"))
		w.poll()
		if got := w.log.String(); !strings.Contains(got, "reloaded proxy policy") {
			t.Errorf("log after a change = %q, want it to contain %q", got, "reloaded proxy policy")
		}
		w.log.Reset()
		w.poll()
		if got := w.log.String(); got != "" {
			t.Errorf("log after the change was loaded = %q, want nothing", got)
		}
	})
}

func TestPolicyWatcherKeepsPoliciesWhenReloadFails(t *testing.T) {
	tests := []struct {
		name     string
		breakCfg func(t *testing.T, w *policyWatch)
	}{
		{"broken fleet.json", func(t *testing.T, w *policyWatch) { w.write(t, "fleet.json", `{`) }},
		{"broken agent file", func(t *testing.T, w *policyWatch) { w.write(t, "agents/solo.json", `{`) }},
		{"missing fleet.json", func(t *testing.T, w *policyWatch) { w.remove(t, "fleet.json") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := startPolicyWatch(t)
				tt.breakCfg(t, w)
				w.poll()
				if got := w.log.String(); !strings.Contains(got, "reload proxy policy failed") {
					t.Errorf("log = %q, want it to contain %q", got, "reload proxy policy failed")
				}
				w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"old.example"}})
			})
		})
	}
}

func TestPolicyWatcherLoadsFixedConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startPolicyWatch(t)
		fixed := agentJSON("fixed.example")
		// As long as fixed, so that only a retry of the failed load finds the fix.
		w.write(t, "agents/solo.json", strings.Repeat("{", len(fixed)))
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"old.example"}})

		w.write(t, "agents/solo.json", fixed)
		w.poll()
		w.wantPolicies(t, map[string][]string{"lead": {"lead.example"}, "solo": {"fixed.example"}})
	})
}

func TestPolicyWatcherStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := startPolicyWatch(t)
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

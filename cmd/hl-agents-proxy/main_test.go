package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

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
	writeFile(t, fleetPath, `{"agents":{"fleet-agent":{"allowHosts":["github.com"]},"open":{}}}`)
	writeFile(t, filepath.Join(dir, "agents", "solo.json"), `{"allowHosts":["api.anthropic.com"]}`)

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

func TestPolicyWatcherReloadUpdatesAndKeepsLastValid(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	agentPath := filepath.Join(dir, "agents", "solo.json")
	writeFile(t, fleetPath, `{"agents":{}}`)
	writeFile(t, agentPath, `{"allowHosts":["api.anthropic.com"]}`)

	h := proxy.NewHandler(proxy.Policy{})
	w := &policyWatcher{fleetPath: fleetPath, handler: h}
	if err := w.reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}

	// Update.
	writeFile(t, agentPath, `{"allowHosts":["github.com","api.github.com"]}`)
	if err := w.reload(); err != nil {
		t.Fatalf("reload after update: %v", err)
	}
	if got, want := h.Policy().AgentPolicies["solo"], []string{"github.com", "api.github.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("solo after update = %v, want %v", got, want)
	}

	// Invalid config keeps the last valid policy.
	writeFile(t, agentPath, `{not json`)
	if err := w.reload(); err == nil {
		t.Fatal("expected reload of invalid config to fail")
	}
	if got, want := h.Policy().AgentPolicies["solo"], []string{"github.com", "api.github.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("solo after failed reload = %v, want %v", got, want)
	}

	// Removal.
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

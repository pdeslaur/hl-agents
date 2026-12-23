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

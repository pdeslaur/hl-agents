package fleet

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigMergesAgentsDir(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(fleetPath, []byte(`{
  "host": "mini01",
  "network": "hl-agents",
  "proxyPort": 3128,
  "agents": {
    "claude": {"image": "old", "dailyCap": 5}
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing agents/ dir succeeds with fleet.json agents only.
	cfg, err := LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 1 || cfg.Agents["claude"].Image != "old" {
		t.Fatalf("agents = %+v", cfg.Agents)
	}

	// Adding agents/*.json merges new agents and overrides existing names.
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "claude.json"), []byte(`{"image": "override", "dailyCap": 10}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "issue-worker.json"), []byte(`{"image": "worker", "dailyCap": 6, "schedule": "1h"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Non-JSON files are ignored.
	if err := os.WriteFile(filepath.Join(agentsDir, "README.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err = LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 2 {
		t.Fatalf("len(agents) = %d, want 2", len(cfg.Agents))
	}
	if cfg.Agents["claude"].Image != "override" || cfg.Agents["claude"].DailyCap != 10 {
		t.Errorf("claude = %+v", cfg.Agents["claude"])
	}
	if cfg.Agents["issue-worker"].Image != "worker" || cfg.Agents["issue-worker"].Schedule != "1h" {
		t.Errorf("issue-worker = %+v", cfg.Agents["issue-worker"])
	}
}

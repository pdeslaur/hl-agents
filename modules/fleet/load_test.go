package fleet

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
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
    "claude": {"clis": [{"image": "old"}], "dailyCap": 5}
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing agents/ dir succeeds with fleet.json agents only.
	cfg, err := LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 1 || cfg.Agents["claude"].CLIs[0].Image != "old" {
		t.Fatalf("agents = %+v", cfg.Agents)
	}

	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "claude.json"), []byte(`{"clis": [{"image": "override"}], "dailyCap": 10}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "issue-worker.json"), []byte(`{"clis": [{"image": "worker"}], "dailyCap": 6, "schedule": "1h"}`), 0o644); err != nil {
		t.Fatal(err)
	}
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
	if cfg.Agents["claude"].CLIs[0].Image != "override" || cfg.Agents["claude"].DailyCap != 10 {
		t.Errorf("claude = %+v", cfg.Agents["claude"])
	}
	if cfg.Agents["issue-worker"].CLIs[0].Image != "worker" || cfg.Agents["issue-worker"].Schedule != "1h" {
		t.Errorf("issue-worker = %+v", cfg.Agents["issue-worker"])
	}
}

func TestLoadConfigKeepsOutdatedAgentsApart(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"fleet.json": `{"agents": {
			"outdated-in-fleet": {"image": "img", "command": ["claude"]},
			"outdated-alone": {"clis": [{"image": "img"}], "allowHosts": ["fleet.example.com"]},
			"updated-alone": {"image": "img", "command": ["claude"]},
			"valid-in-fleet": {"clis": [{"image": "img"}]}
		}}`,
		"agents/outdated-alone.json": `{"image": "img", "command": ["claude"], "allowHosts": ["alone.example.com"]}`,
		"agents/updated-alone.json":  `{"clis": [{"image": "img"}]}`,
		"agents/valid-alone.json":    `{"clis": [{"image": "img"}]}`,
		"agents/no-entry.json":       `{"clis": []}`,
		"agents/two-entries.json":    `{"clis": [{"image": "img"}, {"image": "img"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(cfg.Agents)), []string{"updated-alone", "valid-alone", "valid-in-fleet"}; !slices.Equal(got, want) {
		t.Errorf("Agents = %v, want %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(cfg.Outdated)), []string{"no-entry", "outdated-alone", "outdated-in-fleet", "two-entries"}; !slices.Equal(got, want) {
		t.Errorf("Outdated = %v, want %v", got, want)
	}
	if got, want := cfg.Outdated["outdated-alone"].AllowHosts, []string{"alone.example.com"}; !slices.Equal(got, want) {
		t.Errorf("allowHosts of outdated-alone = %v, want its own file's %v", got, want)
	}
}

package fleet

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func writeConfig(t *testing.T, fleetJSON string, agents map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0o750); err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(fleetPath, []byte(fleetJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, data := range agents {
		if err := os.WriteFile(filepath.Join(dir, "agents", name+".json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return fleetPath
}

func TestLoadConfigSkipsUnreadableAgents(t *testing.T) {
	const (
		valid      = `{"image": "valid"}`
		unreadable = `{"image": "bad", "keepOpen": "10m", "allowHosts": ["github.com"]}`
	)
	tests := []struct {
		name    string
		fleet   string
		agents  map[string]string
		running []string
		skipped []string
	}{
		{
			name:    "agent file",
			fleet:   `{"agents": {}}`,
			agents:  map[string]string{"good": valid, "bad": unreadable},
			running: []string{"good"},
			skipped: []string{"bad"},
		},
		{
			name:    "fleet.json",
			fleet:   `{"agents": {"good": ` + valid + `, "bad": ` + unreadable + `}}`,
			running: []string{"good"},
			skipped: []string{"bad"},
		},
		{
			name:    "agent file that overrides a valid agent",
			fleet:   `{"agents": {"good": ` + valid + `, "bad": ` + valid + `}}`,
			agents:  map[string]string{"bad": unreadable},
			running: []string{"good"},
			skipped: []string{"bad"},
		},
		{
			name:    "valid agent file that overrides an unreadable agent",
			fleet:   `{"agents": {"good": ` + unreadable + `}}`,
			agents:  map[string]string{"good": valid},
			running: []string{"good"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadConfig(writeConfig(t, tc.fleet, tc.agents))
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got := slices.Sorted(maps.Keys(cfg.Agents)); !slices.Equal(got, tc.running) {
				t.Errorf("agents = %v, want %v", got, tc.running)
			}
			if got := slices.Sorted(maps.Keys(cfg.Skipped)); !slices.Equal(got, tc.skipped) {
				t.Errorf("skipped = %v, want %v", got, tc.skipped)
			}
			for name, a := range cfg.Skipped {
				if a.Err == nil || !strings.Contains(a.Err.Error(), "keepOpen") {
					t.Errorf("%s: err = %v, want one that names keepOpen", name, a.Err)
				}
				if want := []string{"github.com"}; !slices.Equal(a.AllowHosts, want) {
					t.Errorf("%s: allowHosts = %v, want %v", name, a.AllowHosts, want)
				}
			}
		})
	}
}

func TestLoadConfigFails(t *testing.T) {
	const badHosts = `{"keepOpen": "10m", "allowHosts": "github.com"}`
	tests := []struct {
		name   string
		fleet  string
		agents map[string]string
	}{
		{"allowHosts of the wrong type in an agent file", `{}`, map[string]string{"bad": badHosts}},
		{"allowHosts of the wrong type in fleet.json", `{"agents": {"bad": ` + badHosts + `}}`, nil},
		{"agent file that isn't valid JSON", `{}`, map[string]string{"bad": `{"image": `}},
		{"fleet.json that isn't valid JSON", `{"agents": `, nil},
		{"fleet setting of the wrong type", `{"network": 1}`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if cfg, err := LoadConfig(writeConfig(t, tc.fleet, tc.agents)); err == nil {
				t.Errorf("LoadConfig = %+v, want an error", cfg)
			}
		})
	}
}

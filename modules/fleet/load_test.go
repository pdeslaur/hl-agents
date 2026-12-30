package fleet

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigMergesAgentsDir(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.WriteFile(fleetPath, []byte(`{
  "host": "mini01",
  "network": "hl-agents",
  "proxyPort": 3128,
  "agents": {
    "claude": {"clis": [{"image": "old"}], "rateLimits": [{"limit": 5, "per": "24h"}]}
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
	if err := os.WriteFile(filepath.Join(agentsDir, "claude.json"), []byte(`{"clis": [{"image": "override"}], "rateLimits": [{"limit": 10, "per": "24h"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "issue-worker.json"), []byte(`{"clis": [{"image": "worker"}], "rateLimits": [{"limit": 6, "per": "24h"}], "schedule": "1h"}`), 0o644); err != nil {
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
	if cfg.Agents["claude"].CLIs[0].Image != "override" || cfg.Agents["claude"].RateLimits[0].Limit != 10 {
		t.Errorf("claude = %+v", cfg.Agents["claude"])
	}
	if cfg.Agents["issue-worker"].CLIs[0].Image != "worker" || cfg.Agents["issue-worker"].Schedule != "1h" {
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
		valid      = `{"clis": [{"image": "valid"}], "rateLimits": []}`
		unreadable = `{"clis": [{"image": "bad"}], "keepOpen": true, "allowHosts": ["github.com"]}`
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

func TestAgentFileWithoutConcurrencyHasOneRun(t *testing.T) {
	const older = `{"clis": [{"image": "ghcr.io/example/agent:latest"}], "rateLimits": [], "dailyAttempts": 2}`
	cfg, err := LoadConfig(writeConfig(t, `{}`, map[string]string{"older": older}))
	if err != nil {
		t.Fatal(err)
	}
	a, ok := cfg.Agents["older"]
	if !ok {
		t.Fatalf("agents = %v, outdated = %v, want older in agents", cfg.Agents, cfg.Outdated)
	}
	if err := a.Check("older"); err != nil {
		t.Errorf("Check() err = %v, want nil", err)
	}
	if got := a.MaxRuns(); got != 1 {
		t.Errorf("MaxRuns() = %d, want 1", got)
	}
}

func TestLoadConfigFails(t *testing.T) {
	const badHosts = `{"keepOpen": true, "allowHosts": "github.com"}`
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
			"valid-in-fleet": {"clis": [{"image": "img"}], "rateLimits": [{"limit": 1, "per": "1h"}]}
		}}`,
		"agents/outdated-alone.json": `{"image": "img", "command": ["claude"], "allowHosts": ["alone.example.com"]}`,
		"agents/updated-alone.json":  `{"clis": [{"image": "img"}], "rateLimits": [{"limit": 1, "per": "1h"}]}`,
		"agents/valid-alone.json":    `{"clis": [{"image": "img"}], "rateLimits": []}`,
		"agents/no-entry.json":       `{"clis": [], "rateLimits": []}`,
		"agents/daily-cap.json":      `{"clis": [{"image": "img"}], "dailyCap": 4}`,
		"agents/trigger.json":        `{"clis": [{"image": "img"}], "rateLimits": [], "schedule": "1h", "trigger": {"githubIssues": {}}, "prompt": "Work"}`,
		"agents/reconciler.json":     `{"clis": [{"image": "img"}], "rateLimits": [], "reconciler": {"githubIssues": {}}, "prompt": "Work"}`,
		"agents/both.json":           `{"clis": [{"image": "img"}], "rateLimits": [], "schedule": "1h", "reconciler": {"githubIssues": {}}, "prompt": "Work"}`,
		"agents/two-entries.json":    `{"clis": [{"image": "img"}, {"image": "img"}], "rateLimits": []}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := LoadConfig(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(cfg.Agents)), []string{"reconciler", "two-entries", "updated-alone", "valid-alone", "valid-in-fleet"}; !slices.Equal(got, want) {
		t.Errorf("Agents = %v, want %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(cfg.Outdated)), []string{"both", "daily-cap", "no-entry", "outdated-alone", "outdated-in-fleet", "trigger"}; !slices.Equal(got, want) {
		t.Errorf("Outdated = %v, want %v", got, want)
	}
	if got, want := cfg.Outdated["outdated-alone"].AllowHosts, []string{"alone.example.com"}; !slices.Equal(got, want) {
		t.Errorf("allowHosts of outdated-alone = %v, want its own file's %v", got, want)
	}
}

func writeFileAt(t *testing.T, path, data string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestConfigFingerprint(t *testing.T) {
	const (
		fleetJSON  = `{"host": "one"}`
		agentJSON  = `{"allowHosts": ["a.example.com"]}`
		sameSize   = `{"allowHosts": ["b.example.com"]}`
		longerJSON = `{"allowHosts": ["longer.example.com"]}`
	)
	before := time.Unix(1_700_000_000, 0)
	after := before.Add(time.Second)
	write := func(name, data string, mtime time.Time) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			writeFileAt(t, filepath.Join(dir, name), data, mtime)
		}
	}
	tests := []struct {
		name    string
		change  func(t *testing.T, dir string)
		changed bool
	}{
		{"fleet.json changes size", write("fleet.json", `{"host": "three"}`, before), true},
		{"fleet.json keeps its size", write("fleet.json", `{"host": "two"}`, after), true},
		{"agent file changes size", write("agents/claude.json", longerJSON, before), true},
		{"agent file keeps its size", write("agents/claude.json", sameSize, after), true},
		{"agent file added", write("agents/worker.json", agentJSON, before), true},
		{"agent file removed", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "agents", "claude.json")); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"nothing changes", func(*testing.T, string) {}, false},
		{"other file added", write("agents/notes.txt", "notes", before), false},
		{"other file modified", write("agents/README.txt", "modified", after), false},
		{"folder added", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "agents", "nested.json"), 0o750); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fleetPath := writeConfig(t, fleetJSON, nil)
			dir := filepath.Dir(fleetPath)
			writeFileAt(t, fleetPath, fleetJSON, before)
			writeFileAt(t, filepath.Join(dir, "agents", "claude.json"), agentJSON, before)
			writeFileAt(t, filepath.Join(dir, "agents", "README.txt"), "ignore", before)

			first := ConfigFingerprint(fleetPath)
			tc.change(t, dir)
			if second := ConfigFingerprint(fleetPath); (second != first) != tc.changed {
				t.Errorf("fingerprint went from %q to %q, want changed = %t", first, second, tc.changed)
			}
		})
	}
}

func TestConfigFingerprintWithoutAgentsDir(t *testing.T) {
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	writeFileAt(t, fleetPath, `{}`, time.Unix(1_700_000_000, 0))

	first := ConfigFingerprint(fleetPath)
	if first == "" {
		t.Error("fingerprint is empty, want one that describes fleet.json")
	}
	if second := ConfigFingerprint(fleetPath); second != first {
		t.Errorf("fingerprint went from %q to %q, want no change", first, second)
	}
}

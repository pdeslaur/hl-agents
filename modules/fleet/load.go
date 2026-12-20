package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LoadConfig reads fleet.json and merges any per-agent JSON files from the
// sibling agents/ directory. Per-agent files override entries in fleet.json
// with the same name. A missing agents/ directory is ignored.
func LoadConfig(fleetPath string) (Config, error) {
	raw, err := os.ReadFile(fleetPath)
	if err != nil {
		return Config{}, fmt.Errorf("read fleet config %s: %w", fleetPath, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse fleet config %s: %w", fleetPath, err)
	}
	if cfg.Agents == nil {
		cfg.Agents = map[string]Agent{}
	}

	agentsDir := filepath.Join(filepath.Dir(fleetPath), "agents")
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read agents dir %s: %w", agentsDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".json")
		p := filepath.Join(agentsDir, entry.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			return Config{}, fmt.Errorf("read agent config %s: %w", p, err)
		}
		var a Agent
		if err := json.Unmarshal(data, &a); err != nil {
			return Config{}, fmt.Errorf("parse agent config %s: %w", p, err)
		}
		cfg.Agents[name] = a
	}
	return cfg, nil
}

// ConfigFingerprint summarizes the size and modification time of fleet.json
// and every agents/*.json file next to it. It changes when any of those files
// is written, added or removed, so a poller can skip LoadConfig otherwise.
func ConfigFingerprint(fleetPath string) string {
	var parts []string
	if fi, err := os.Stat(fleetPath); err == nil {
		parts = append(parts, fmt.Sprintf("fleet:%d:%d", fi.Size(), fi.ModTime().UnixNano()))
	}
	agentsDir := filepath.Join(filepath.Dir(fleetPath), "agents")
	entries, err := os.ReadDir(agentsDir)
	if err == nil {
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if fi, err := os.Stat(filepath.Join(agentsDir, name)); err == nil {
				parts = append(parts, fmt.Sprintf("%s:%d:%d", name, fi.Size(), fi.ModTime().UnixNano()))
			}
		}
	}
	return strings.Join(parts, "|")
}

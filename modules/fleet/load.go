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

// LoadConfig reads fleet.json and the agents/*.json files next to it, if any, which override its agents by name.
// An agent is in either Agents or Outdated, never in both.
func LoadConfig(fleetPath string) (Config, error) {
	raw, err := os.ReadFile(fleetPath)
	if err != nil {
		return Config{}, fmt.Errorf("read fleet config %s: %w", fleetPath, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse fleet config %s: %w", fleetPath, err)
	}
	agents := cfg.Agents
	cfg.Agents, cfg.Outdated = map[string]Agent{}, map[string]Agent{}
	for name, a := range agents {
		cfg.setAgent(name, a)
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
		cfg.setAgent(name, a)
	}
	return cfg, nil
}

func (c *Config) setAgent(name string, a Agent) {
	delete(c.Agents, name)
	delete(c.Outdated, name)
	if _, err := a.CLI(); err != nil {
		c.Outdated[name] = a
		return
	}
	c.Agents[name] = a
}

// ConfigFingerprint changes when fleet.json or an agents/*.json file next to it is written, added or removed,
// so a poller can skip LoadConfig otherwise.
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

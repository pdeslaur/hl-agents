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
// An agent is in only one of Agents, Outdated and Skipped. One with a setting that can't be read is in Skipped,
// unless that setting is allowHosts, which is an error.
func LoadConfig(fleetPath string) (Config, error) {
	raw, err := os.ReadFile(fleetPath)
	if err != nil {
		return Config{}, fmt.Errorf("read fleet config %s: %w", fleetPath, err)
	}
	var file struct {
		Config
		Agents map[string]json.RawMessage `json:"agents"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return Config{}, fmt.Errorf("parse fleet config %s: %w", fleetPath, err)
	}
	cfg := file.Config
	cfg.Agents, cfg.Outdated, cfg.Skipped = map[string]Agent{}, map[string]Agent{}, map[string]SkippedAgent{}
	for name, data := range file.Agents {
		if err := cfg.addAgent(name, data); err != nil {
			return Config{}, fmt.Errorf("parse agent %q in %s: %w", name, fleetPath, err)
		}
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
		if err := cfg.addAgent(name, data); err != nil {
			return Config{}, fmt.Errorf("parse agent config %s: %w", p, err)
		}
	}
	return cfg, nil
}

// addAgent replaces any agent called name, even when it skips the one in data.
func (c *Config) addAgent(name string, data []byte) error {
	// Decoded on its own, because json.Unmarshal reports only the first setting of the wrong type.
	var raw struct {
		AllowHosts []string        `json:"allowHosts"`
		Trigger    json.RawMessage `json:"trigger"` // what an older hl called reconciler
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	delete(c.Agents, name)
	delete(c.Outdated, name)
	delete(c.Skipped, name)
	var a Agent
	if err := json.Unmarshal(data, &a); err != nil {
		c.Skipped[name] = SkippedAgent{Err: err, AllowHosts: raw.AllowHosts}
		return nil
	}
	if len(a.CLIs) == 0 || a.RateLimits == nil || raw.Trigger != nil || a.checkSchedule() != nil {
		c.Outdated[name] = a
		return nil
	}
	c.Agents[name] = a
	return nil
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

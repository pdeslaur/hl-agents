package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chainguard-dev/clog"
)

func TestLoadConfigLogsSkippedAgents(t *testing.T) {
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(fleetPath, []byte(`{"agents":{"good":{},"bad":{"keepOpen":"10m"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var log bytes.Buffer
	ctx := clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&log, nil)))
	cfg, err := loadConfig(ctx, fleetPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if _, ok := cfg.Agents["good"]; !ok || len(cfg.Agents) != 1 {
		t.Errorf("agents = %v, want only good", cfg.Agents)
	}
	for _, want := range []string{"agent=bad", "apply it again"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log = %q, want it to contain %q", log.String(), want)
		}
	}
	if strings.Contains(log.String(), "agent=good") {
		t.Errorf("log = %q, want nothing about good", log.String())
	}
}

package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chainguard-dev/clog"
)

func TestLoadConfigLogsOutdatedAgents(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"fleet.json":           `{"agents":{"outdated":{"clis":[{"image":"img"}]},"valid":{"clis":[{"image":"img"}]}}}`,
		"agents/outdated.json": `{"image":"img","command":["claude"]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&log, nil)))

	cfg, err := loadConfig(ctx, fleetPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if _, ok := cfg.Agents["valid"]; !ok || len(cfg.Agents) != 1 {
		t.Errorf("Agents = %+v, want only valid", cfg.Agents)
	}
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "apply it again") || !strings.Contains(got, "agent=outdated") {
		t.Errorf("log = %q, want only that outdated has to be applied again", got)
	}
}

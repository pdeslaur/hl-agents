package dispatcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type fakeFilesCLI struct {
	harness.CLI
	files func(harness.Options) (map[string][]byte, error)
}

func (f fakeFilesCLI) GuestFiles(o harness.Options) (map[string][]byte, error) {
	if f.files == nil {
		return nil, nil
	}
	return f.files(o)
}

func TestDispatchGuestFiles(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	srv := &Server{
		Config: fleet.Config{
			WorkDir:  workDir,
			StateDir: stateDir,
			Agents: map[string]fleet.Agent{
				"worker": {CLIs: []fleet.CLI{{Image: "img", Command: []string{"claude"}, Model: "opus"}}, DailyCap: 10},
			},
		},
	}

	var seen map[string]string
	var hostPaths []string
	var sawOpts harness.Options
	fr := &fakeRunner{run: func(req runner.RunRequest) {
		seen = map[string]string{}
		hostPaths = nil
		for _, m := range mountsNamed(req, "file") {
			if !m.ReadOnly || m.Relabel != runner.RelabelPrivate {
				t.Errorf("guest file mount %+v, want read-only private", m)
			}
			if strings.HasPrefix(m.HostPath, workDir) {
				t.Errorf("guest file %s lives inside WorkDir %s", m.HostPath, workDir)
			}
			raw, err := os.ReadFile(m.HostPath)
			if err != nil {
				t.Errorf("read guest file %s: %v", m.HostPath, err)
				continue
			}
			seen[m.GuestPath] = string(raw)
			hostPaths = append(hostPaths, m.HostPath)
		}
	}}
	srv.Runner = fr
	ctx := context.Background()

	// A CLI that returns files gets them mounted for that run and removed after.
	p, err := srv.prepare(ctx, DispatchRequest{Agent: "worker", Label: "run-1"})
	if err != nil {
		t.Fatal(err)
	}
	p.cli = fakeFilesCLI{
		CLI: p.cli,
		files: func(o harness.Options) (map[string][]byte, error) {
			sawOpts = o
			return map[string][]byte{
				"/root/.gemini/antigravity-cli/mcp_config.json": []byte(`{"mcpServers":{}}`),
				"/etc/agent/extra.txt":                          []byte("hello"),
			}, nil
		},
	}
	srv.execute(ctx, p)

	if p.record.Status != "succeeded" {
		t.Fatalf("status = %q, err = %q, want succeeded", p.record.Status, p.record.Error)
	}
	if sawOpts.Model != "opus" || sawOpts.FinishFile == "" {
		t.Errorf("GuestFiles saw opts = %+v, want Model and FinishFile set", sawOpts)
	}
	if len(seen) != 2 ||
		seen["/root/.gemini/antigravity-cli/mcp_config.json"] != `{"mcpServers":{}}` ||
		seen["/etc/agent/extra.txt"] != "hello" {
		t.Errorf("files seen by the run = %v", seen)
	}
	for _, hp := range hostPaths {
		if _, err := os.Stat(hp); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("guest file %s left after the run: %v", hp, err)
		}
		if _, err := os.Stat(filepath.Dir(hp)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("guest files folder %s left after the run: %v", filepath.Dir(hp), err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(stateDir, "files")); len(entries) != 0 {
		t.Errorf("files root holds %d entries after the run, want none", len(entries))
	}

	// A CLI that fails to build its guest files fails setup without running.
	called := false
	fr.run = func(runner.RunRequest) { called = true }
	p, err = srv.prepare(ctx, DispatchRequest{Agent: "worker", Label: "run-err"})
	if err != nil {
		t.Fatal(err)
	}
	p.cli = fakeFilesCLI{
		CLI: p.cli,
		files: func(harness.Options) (map[string][]byte, error) {
			return nil, errors.New("boom")
		},
	}
	srv.execute(ctx, p)
	if called {
		t.Error("runner called when GuestFiles failed")
	}
	if p.record.Status != "failed" || !strings.Contains(p.record.Error, "boom") {
		t.Errorf("record = %+v, want failed with boom", p.record)
	}

	// Standard CLI returns no files, so nothing is mounted.
	fr.run = nil
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "worker", Label: "run-plain"}); err != nil {
		t.Fatal(err)
	}
	if files := mountsNamed(fr.lastReq, "file"); len(files) != 0 {
		t.Errorf("Files for standard CLI = %v, want none", files)
	}
}

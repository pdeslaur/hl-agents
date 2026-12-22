package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestDispatchShortAgyModel(t *testing.T) {
	const list = "claude-opus-5-5-medium Claude Opus 5.5 (Medium)\n" +
		"claude-opus-5-5-high Claude Opus 5.5 (High)\n" +
		"gemini-4-neon-medium Gemini 4 Neon (Medium)\n"
	// The Gemini group is full and the Claude one isn't, or the other way round.
	report := func(gemini, claude float64) string {
		reset := time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
		return fmt.Sprintf(`{"command":{"data":{"groups":[
			{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]},
			{"name":"Claude and GPT models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]}]}}}`,
			gemini, reset, claude, reset)
	}
	limit := &fleet.UsageLimit{Plan: usage.PlanGoogle, MaxPercent: 60}

	for name, tc := range map[string]struct {
		model  string
		limit  *fleet.UsageLimit
		models string // what agy models prints, nothing when it fails
		report string // what agy usage prints, nothing when it fails
		runErr error  // how the check's microVM fails

		wantCheck string // what the check runs, none when it's empty
		wantModel string // the run's --model, no run when it's empty
		wantErr   error
	}{
		"effort":                {model: "claude-opus-high", models: list, wantCheck: "models", wantModel: "claude-opus-5-5-high"},
		"no effort":             {model: "claude-opus", models: list, wantCheck: "models", wantModel: "claude-opus-5-5-medium"},
		"gemini":                {model: "gemini-neon-medium", models: list, wantCheck: "models", wantModel: "gemini-4-neon-medium"},
		"full name":             {model: "claude-opus-5-5-high", models: list, wantModel: "claude-opus-5-5-high"},
		"display name":          {model: "Orchestrator (Neon)", models: list, wantModel: "Orchestrator (Neon)"},
		"no match":              {model: "claude-nosuch", models: list, wantCheck: "models", wantErr: errInvalidRequest},
		"no list":               {model: "claude-opus", wantCheck: "models", wantModel: "claude-opus"},
		"check doesn't start":   {model: "claude-opus", runErr: errors.New("no microVM"), wantCheck: "models", wantModel: "claude-opus"},
		"limit":                 {model: "claude-opus", limit: limit, models: list, report: report(0.01, 0.9), wantCheck: "models usage", wantModel: "claude-opus-5-5-medium"},
		"limit, over":           {model: "claude-opus", limit: limit, models: list, report: report(0.9, 0.01), wantCheck: "models usage", wantErr: ErrUsageLimitReached},
		"limit, no match":       {model: "claude-nosuch", limit: limit, models: list, report: report(0.9, 0.9), wantCheck: "models usage", wantErr: errInvalidRequest},
		"limit, no report":      {model: "claude-opus", limit: limit, models: list, wantCheck: "models usage", wantModel: "claude-opus-5-5-medium"},
		"limit, no list":        {model: "claude-opus", limit: limit, report: report(0.01, 0.9), wantCheck: "models usage", wantModel: "claude-opus"},
		"limit, no list, over":  {model: "claude-opus", limit: limit, report: report(0.9, 0.01), wantCheck: "models usage", wantErr: ErrUsageLimitReached},
		"limit, full name":      {model: "claude-opus-5-5-high", limit: limit, report: report(0.01, 0.9), wantCheck: "usage", wantModel: "claude-opus-5-5-high"},
		"limit, display name":   {model: "Orchestrator (Neon)", limit: limit, report: report(0.9, 0.01), wantCheck: "usage", wantModel: "Orchestrator (Neon)"},
		"limit, neither output": {model: "claude-opus", limit: limit, wantCheck: "models usage", wantModel: "claude-opus"},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			quotas, err := quota.Open(filepath.Join(stateDir, "quota.json"))
			if err != nil {
				t.Fatal(err)
			}
			var checked, ran string
			fr := &fakeRunner{}
			fr.run = func(req runner.RunRequest) {
				fr.result, fr.err = runner.RunResult{}, nil
				if req.Command[0] != "sh" {
					ran = req.Command[slices.Index(req.Command, "--model")+1]
					return
				}
				m, ok := mountAt(req, usage.GuestDir)
				if !ok || !req.ClearEntrypoint || req.WorkDir != "" || len(req.ExtraEnv) != 0 {
					t.Errorf("check request = %+v", req)
				}
				var checks []string
				for _, c := range []struct{ name, args, file, output string }{
					{"models", `"$0" models`, "models.txt", tc.models},
					{"usage", `"$0" usage --json`, "usage.json", tc.report},
				} {
					if !strings.Contains(req.Command[2], c.args) {
						continue
					}
					checks = append(checks, c.name)
					fr.result.ExitCode = 0
					if c.output == "" {
						fr.result.ExitCode = 1
					} else if err := os.WriteFile(filepath.Join(m.HostPath, c.file), []byte(c.output), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				checked = strings.Join(checks, " ")
				fr.err = tc.runErr
			}
			srv := &Server{
				Config: fleet.Config{
					WorkDir:  t.TempDir(),
					StateDir: stateDir,
					Agents: map[string]fleet.Agent{"agy": {
						CLIs: []fleet.CLI{{
							Image:      "ghcr.io/example/agent-agy:latest",
							CLI:        "agy",
							Model:      tc.model,
							Command:    []string{"agy", "-p"},
							UsageLimit: tc.limit,
						}},
						DailyCap: 5,
					}},
				},
				Quotas: quotas,
				Runner: fr,
			}
			rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "agy", prompt: "Fix it"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Dispatch() = %v, want %v", err, tc.wantErr)
			}
			if checked != tc.wantCheck || ran != tc.wantModel {
				t.Errorf("checked %q, ran %q, want %q, %q", checked, ran, tc.wantCheck, tc.wantModel)
			}
			wantUsed := 1
			if tc.wantErr != nil {
				wantUsed = 0
			} else if rec.Model != tc.model {
				t.Errorf("record model = %q, want the configured %q", rec.Model, tc.model)
			}
			if used := quotas.Counts()["agy"]; used != wantUsed {
				t.Errorf("dailyCap used = %d, want %d", used, wantUsed)
			}
			if left, _ := filepath.Glob(filepath.Join(stateDir, "usage", "google", "*")); len(left) != 0 {
				t.Errorf("check folders left behind: %q", left)
			}
		})
	}
}

// TestDispatchFollowsNewAgyModel checks that a newer version is used by the
// next run, with the same config.
func TestDispatchFollowsNewAgyModel(t *testing.T) {
	list := "claude-opus-5-9-medium\n"
	var ran []string
	fr := &fakeRunner{}
	fr.run = func(req runner.RunRequest) {
		if m, ok := mountAt(req, usage.GuestDir); ok {
			if err := os.WriteFile(filepath.Join(m.HostPath, "models.txt"), []byte(list), 0o600); err != nil {
				t.Fatal(err)
			}
			return
		}
		ran = append(ran, req.Command[len(req.Command)-1])
	}
	srv := &Server{
		Config: fleet.Config{
			WorkDir:  t.TempDir(),
			StateDir: t.TempDir(),
			Agents:   map[string]fleet.Agent{"agy": {CLIs: []fleet.CLI{{CLI: "agy", Model: "claude-opus", Command: []string{"agy", "-p"}}}}},
		},
		Runner: fr,
	}
	for range 2 {
		if _, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "agy", prompt: "Fix it"}); err != nil {
			t.Fatal(err)
		}
		list += "claude-opus-5-10-medium\n"
	}
	if want := []string{"claude-opus-5-9-medium", "claude-opus-5-10-medium"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
}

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

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestDispatchUsageLimit(t *testing.T) {
	stateDir := t.TempDir()
	fr := &fakeRunner{}
	agent := testAgent()
	agent.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: "claude", MaxPercent: 60}
	srv := newTestServer(t, stateDir, "worker", agent)
	srv.Runner = fr
	usageDir := filepath.Join(stateDir, "usage", "claude")
	report := func(percent int, resetsAt time.Time) {
		t.Helper()
		raw := fmt.Sprintf(`{"rate_limits":{"seven_day":{"used_percentage":%d,"resets_at":%d}}}`, percent, resetsAt.Unix())
		if err := os.WriteFile(filepath.Join(usageDir, "usage.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dispatch := func() error {
		_, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "worker"})
		return err
	}

	// Without a report, the run starts and is set up to write one.
	if err := dispatch(); err != nil {
		t.Fatalf("Dispatch() without a report: %v", err)
	}
	if m, ok := mountAt(fr.lastReq, usage.GuestDir); !ok || m.HostPath != usageDir || m.ReadOnly || m.Relabel != runner.RelabelShared || !slices.Contains(fr.lastReq.Command, "--settings") {
		t.Errorf("run request = %+v, want a usage report", fr.lastReq)
	}

	// Right after the reset, maxPercent applies.
	week := 7 * 24 * time.Hour
	report(59, time.Now().Add(week))
	if err := dispatch(); err != nil {
		t.Fatalf("Dispatch() under the limit: %v", err)
	}

	report(61, time.Now().Add(week))
	if err := dispatch(); !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch() over the limit = %v, want ErrUsageLimitReached", err)
	}
	if got := runsCounted(srv, "worker"); got != 2 {
		t.Errorf("quota used = %d, want 2", got)
	}

	// Close to the reset, the share kept for you is almost gone.
	report(90, time.Now().Add(time.Hour))
	if err := dispatch(); err != nil {
		t.Fatalf("Dispatch() close to the reset: %v", err)
	}
	report(95, time.Now().Add(time.Hour))
	if err := dispatch(); !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch() at the ceiling = %v, want ErrUsageLimitReached", err)
	}

	report(60, time.Now().Add(-time.Minute))
	if err := dispatch(); err != nil {
		t.Fatalf("Dispatch() after the reset: %v", err)
	}

	// Only a new run can replace a broken report, so it doesn't block.
	if err := os.WriteFile(filepath.Join(usageDir, "usage.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dispatch(); err != nil {
		t.Fatalf("Dispatch() with a broken report: %v", err)
	}
}

func TestDispatchGoogleUsageLimit(t *testing.T) {
	stateDir := t.TempDir()
	week := 7 * 24 * time.Hour
	googleReport := func(geminiRemaining, thirdPartyRemaining float64) string {
		reset := time.Now().Add(week).UTC().Format(time.RFC3339)
		return fmt.Sprintf(`{"command":{"data":{"groups":[
			{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]},
			{"name":"Claude and GPT models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]}]}}}`,
			geminiRemaining, reset, thirdPartyRemaining, reset)
	}
	report, code := googleReport(0.5, 0.01), 0
	var checks []runner.RunRequest
	var runs []runner.RunRequest
	fr := &fakeRunner{}
	fr.run = func(req runner.RunRequest) {
		fr.result = runner.RunResult{}
		if req.Command[0] == "sh" {
			checks = append(checks, req)
			fr.result.ExitCode = code
			if report != "" {
				m, ok := mountAt(req, usage.GuestDir)
				if !ok {
					t.Fatal("usage check missing usage mount")
				}
				if err := os.WriteFile(filepath.Join(m.HostPath, "usage.json"), []byte(report), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return
		}
		runs = append(runs, req)
	}
	gemini := testAgent()
	gemini.CLIs[0].Image = "ghcr.io/example/agent-agy:latest"
	gemini.CLIs[0].CLI = "agy"
	gemini.CLIs[0].Model = "gemini-3-pro"
	gemini.CLIs[0].Command = []string{"agy", "-p"}
	gemini.Prompt = "Fix it"
	gemini.CLIs[0].OAuth = &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/agy.json", GuestPath: "/root/.gemini/token"}
	gemini.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: "google", MaxPercent: 60}
	claude := testAgent()
	claude.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: "claude", MaxPercent: 60}
	srv := newTestServer(t, stateDir, "gemini", gemini)
	srv.Config.Agents["claude"] = claude
	srv.Runner = fr
	// The Claude plan is full, which must not hold back the agy agent.
	claudeDir := filepath.Join(stateDir, "usage", "claude")
	if err := os.MkdirAll(claudeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"rate_limits":{"seven_day":{"used_percentage":99,"resets_at":%d}}}`, time.Now().Add(week).Unix())
	if err := os.WriteFile(filepath.Join(claudeDir, "usage.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatch := func(agent string) error {
		_, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: agent, prompt: "Fix it"})
		return err
	}

	if err := dispatch("gemini"); err != nil {
		t.Fatalf("Dispatch() under the limit: %v", err)
	}
	if len(checks) != 1 || len(runs) != 1 {
		t.Fatalf("checks = %d, runs = %d, want 1 each", len(checks), len(runs))
	}
	check := checks[0]
	oauth, hasOAuth := mountAt(check, "/root/.gemini/token")
	if check.Image != "ghcr.io/example/agent-agy:latest" || !hasOAuth || oauth.HostPath != "/var/lib/hl-agents/oauth/agy.json" ||
		!oauth.ReadOnly || oauth.Relabel != runner.RelabelShared ||
		check.ProxyURL != "http://gemini:x@hl-agents-proxy:3128" || check.Network != "hl-agents" {
		t.Errorf("check request = %+v", check)
	}
	if check.WorkDir != "" || len(check.ExtraEnv) != 0 || check.TTL <= 0 || check.KeepOpen != 0 || !check.ClearEntrypoint || !strings.Contains(strings.Join(check.Command, " "), "usage --json") {
		t.Errorf("check request = %+v, want only agy usage --json with ClearEntrypoint", check)
	}
	if !strings.HasPrefix(check.ContainerName, "hl-agents_gemini_usage_") {
		t.Errorf("check container name = %q", check.ContainerName)
	}
	usageMount, hasUsage := mountAt(check, usage.GuestDir)
	if !hasUsage || !strings.HasPrefix(usageMount.HostPath, filepath.Join(stateDir, "usage", "google")+"/") || usageMount.ReadOnly || usageMount.Relabel != runner.RelabelShared {
		t.Errorf("check usage mount = %+v (ok=%v)", usageMount, hasUsage)
	}
	if _, err := os.Stat(usageMount.HostPath); !os.IsNotExist(err) {
		t.Errorf("check usage folder still there: %v", err)
	}
	if m, ok := mountAt(runs[0], usage.GuestDir); ok {
		t.Errorf("agy run mounts usage folder %+v", m)
	}

	report = googleReport(0.3, 0.01)
	if err := dispatch("gemini"); !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch() over the limit = %v, want ErrUsageLimitReached", err)
	}
	if len(runs) != 1 {
		t.Errorf("runs = %d, want 1", len(runs))
	}

	// A full Google plan doesn't hold back the Claude agent, whose own plan decides.
	if err := dispatch("claude"); !errors.Is(err, ErrUsageLimitReached) || !strings.Contains(err.Error(), "claude plan") {
		t.Fatalf("Dispatch() of the claude agent = %v, want its own plan's limit", err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "usage.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dispatch("claude"); err != nil {
		t.Fatalf("Dispatch() of the claude agent: %v", err)
	}
	if len(checks) != 2 {
		t.Errorf("checks = %d, want none for the claude agent", len(checks))
	}

	// A check that fails doesn't block.
	report, code = "", 0
	if err := dispatch("gemini"); err != nil {
		t.Fatalf("Dispatch() without a report: %v", err)
	}
	report = "{"
	if err := dispatch("gemini"); err != nil {
		t.Fatalf("Dispatch() with an invalid report: %v", err)
	}
	report, code = googleReport(0.3, 0.01), 1
	if err := dispatch("gemini"); err != nil {
		t.Fatalf("Dispatch() with a failed check: %v", err)
	}
	if len(runs) != 5 {
		t.Errorf("runs = %d, want 5", len(runs))
	}

	// With an agy entrypoint, a command without a program (["-p"] or []) still runs agy in the usage check.
	for _, command := range [][]string{{"-p"}, {}} {
		srv.Config.Agents["gemini-entrypoint"] = fleet.Agent{
			CLIs: []fleet.CLI{{
				Image:      "ghcr.io/example/agent-agy:latest",
				CLI:        "agy",
				Model:      "gemini-3-pro",
				Command:    command,
				OAuth:      &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/agy.json", GuestPath: "/root/.gemini/token"},
				UsageLimit: &fleet.UsageLimit{Plan: "google", MaxPercent: 60},
			}},
			RateLimits:    []fleet.RateLimit{{Limit: 10, Per: "24h"}},
			DailyAttempts: 2,
			Prompt:        "Fix it",
		}
		before := len(checks)
		report, code = googleReport(0.8, 0.01), 0
		if err := dispatch("gemini-entrypoint"); err != nil {
			t.Fatalf("Dispatch() with command %q: %v", command, err)
		}
		if len(checks) != before+1 {
			t.Fatalf("checks with command %q = %d, want 1", command, len(checks)-before)
		}
		epCheck := checks[len(checks)-1]
		if !epCheck.ClearEntrypoint {
			t.Errorf("check with command %q: ClearEntrypoint = false, want true", command)
		}
		if got := epCheck.Command[len(epCheck.Command)-1]; got != "agy" {
			t.Errorf("check program with command %q = %q, want %q (cmd: %v)", command, got, "agy", epCheck.Command)
		}
	}

	// Each model checks its own quota group, also when a Gemini model's name doesn't start with "gemini".
	srv.Config.Agents["agy-claude"] = fleet.Agent{
		CLIs: []fleet.CLI{{
			Image:      "ghcr.io/example/agent-agy:latest",
			CLI:        "agy",
			Model:      "claude-opus-5-5-medium",
			Command:    []string{"agy", "-p"},
			OAuth:      &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/agy.json", GuestPath: "/root/.gemini/token"},
			UsageLimit: &fleet.UsageLimit{Plan: "google", MaxPercent: 60},
		}},
		RateLimits:    []fleet.RateLimit{{Limit: 10, Per: "24h"}},
		DailyAttempts: 2,
		Prompt:        "Fix it",
	}
	srv.Config.Agents["agy-orchestrator"] = fleet.Agent{
		CLIs: []fleet.CLI{{
			Image:      "ghcr.io/example/agent-agy:latest",
			CLI:        "agy",
			Model:      "Orchestrator (Neon)",
			Command:    []string{"agy", "-p"},
			OAuth:      &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/agy.json", GuestPath: "/root/.gemini/token"},
			UsageLimit: &fleet.UsageLimit{Plan: "google", MaxPercent: 60},
		}},
		RateLimits:    []fleet.RateLimit{{Limit: 10, Per: "24h"}},
		DailyAttempts: 2,
		Prompt:        "Fix it",
	}

	// Gemini Models at 99% blocks Orchestrator (Neon) but not Claude-on-agy.
	report, code = googleReport(0.01, 0.5), 0
	if err := dispatch("agy-claude"); err != nil {
		t.Fatalf("Dispatch(agy-claude) with Gemini full: %v", err)
	}
	if err := dispatch("agy-orchestrator"); !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch(agy-orchestrator) with Gemini full = %v, want ErrUsageLimitReached", err)
	}

	// Claude and GPT models over maxPercent blocks Claude-on-agy but not Gemini-on-agy.
	report, code = googleReport(0.5, 0.3), 0
	if err := dispatch("agy-claude"); !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch(agy-claude) over Claude/GPT limit = %v, want ErrUsageLimitReached", err)
	}
	if err := dispatch("agy-orchestrator"); err != nil {
		t.Fatalf("Dispatch(agy-orchestrator) over Claude/GPT limit: %v", err)
	}
	if err := dispatch("gemini"); err != nil {
		t.Fatalf("Dispatch(gemini) over Claude/GPT limit: %v", err)
	}
}

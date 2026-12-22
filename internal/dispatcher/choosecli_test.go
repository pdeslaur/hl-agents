package dispatcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// reportClaude saves a report of the Claude plan's usage, as a run does.
func reportClaude(t *testing.T, s *Server, percent int) {
	t.Helper()
	writeClaudeReport(t, s, fmt.Sprintf(`{"rate_limits":{"seven_day":{"used_percentage":%d,"resets_at":%d}}}`, percent, time.Now().Add(7*24*time.Hour).Unix()))
}

func writeClaudeReport(t *testing.T, s *Server, raw string) {
	t.Helper()
	dir := usage.Dir(s.Config.StateDir, usage.PlanClaude)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "usage.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// twoPlans is a server whose agent, worker, prefers Claude Code to agy.
type twoPlans struct {
	*Server
	// googlePercent is what the Google check reports.
	googlePercent int
	// checks and runs are the images of the microVMs that were started.
	checks, runs []string
	result       runner.RunResult
	runErr       error
	log          logBuffer
	ctx          context.Context
}

func newTwoPlans(t *testing.T) *twoPlans {
	t.Helper()
	agent := testAgent()
	agent.CLIs = []fleet.CLI{
		{Image: "ghcr.io/example/claude", Command: []string{"claude", "-p"}, UsageLimit: &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 60}},
		{Image: "ghcr.io/example/agy", CLI: "agy", Model: "gemini-3-pro", Command: []string{"agy", "-p"}, UsageLimit: &fleet.UsageLimit{Plan: usage.PlanGoogle, MaxPercent: 60}},
	}
	agent.Prompt = "Fix it"
	p := &twoPlans{Server: newTestServer(t, t.TempDir(), "worker", agent)}
	p.ctx = clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&p.log, nil)))
	p.Runner = runnerFunc(func(req runner.RunRequest) (runner.RunResult, error) {
		if req.Command[0] != "sh" {
			p.runs = append(p.runs, req.Image)
			return p.result, p.runErr
		}
		p.checks = append(p.checks, req.Image)
		m, _ := mountAt(req, usage.GuestDir)
		report := fmt.Sprintf(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":%g,"reset_time":%q}]}]}}}`,
			1-float64(p.googlePercent)/100, time.Now().Add(7*24*time.Hour).UTC().Format(time.RFC3339))
		return runner.RunResult{}, os.WriteFile(filepath.Join(m.HostPath, "usage.json"), []byte(report), 0o600)
	})
	return p
}

type runnerFunc func(runner.RunRequest) (runner.RunResult, error)

func (f runnerFunc) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	return f(req)
}

func (p *twoPlans) dispatch() (RunRecord, error) {
	return p.Dispatch(p.ctx, DispatchRequest{Agent: "worker", prompt: "Fix it", attemptKey: "item"})
}

func TestRunUsesFirstCLIWithRoom(t *testing.T) {
	p := newTwoPlans(t)
	steps := []struct {
		name   string
		report func()
		cli    string
		model  string
		image  string
		checks int
	}{
		{"first at its limit", func() { reportClaude(t, p.Server, 61) }, "agy", "gemini-3-pro", "ghcr.io/example/agy", 1},
		{"first has room again", func() { reportClaude(t, p.Server, 10) }, "claude", "", "ghcr.io/example/claude", 1},
		{"unreadable report", func() { writeClaudeReport(t, p.Server, "{") }, "claude", "", "ghcr.io/example/claude", 1},
	}
	for i, tc := range steps {
		tc.report()
		rec, err := p.dispatch()
		if err != nil {
			t.Fatalf("%s: Dispatch() = %v", tc.name, err)
		}
		if image := p.runs[len(p.runs)-1]; rec.CLI != tc.cli || rec.Model != tc.model || image != tc.image {
			t.Errorf("%s: cli = %q, model = %q, image = %q, want %q, %q, %q", tc.name, rec.CLI, rec.Model, image, tc.cli, tc.model, tc.image)
		}
		if len(p.checks) != tc.checks {
			t.Errorf("%s: %d Google checks so far, want %d", tc.name, len(p.checks), tc.checks)
		}
		counts := p.Quotas.Counts()
		if counts["worker"] != i+1 || counts["item"] != i+1 {
			t.Errorf("%s: counted %d runs and %d attempts, want %d each", tc.name, counts["worker"], counts["item"], i+1)
		}
	}
	if log := p.log.String(); strings.Count(log, "trying the agent's next CLI") != 1 || !strings.Contains(log, "cli=claude") || !strings.Contains(log, "claude plan has used 61%") {
		t.Errorf("log = %s, want why claude was skipped, once", log)
	}
}

func TestEveryPlanAtItsLimit(t *testing.T) {
	p := newTwoPlans(t)
	reportClaude(t, p.Server, 61)
	p.googlePercent = 70

	_, err := p.dispatch()
	if !errors.Is(err, ErrUsageLimitReached) {
		t.Fatalf("Dispatch() = %v, want ErrUsageLimitReached", err)
	}
	p.runScheduled(p.ctx, "worker")
	var skipped string
	for line := range strings.Lines(p.log.String()) {
		if strings.Contains(line, `msg="skipping scheduled run"`) {
			skipped = line
		}
	}
	for _, want := range []string{"claude plan has used 61%", "google plan has used 70%"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q in it", err, want)
		}
		if !strings.Contains(skipped, want) {
			t.Errorf("log line = %q, want %q in it", skipped, want)
		}
	}
	w := httptest.NewRecorder()
	p.Handler(p.ctx).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/runs", bytes.NewBufferString(`{"agent":"worker"}`)))
	if w.Code != http.StatusTooManyRequests {
		t.Errorf("POST /runs = %d %s, want 429", w.Code, w.Body)
	}
	if got := p.Quotas.Counts()["worker"]; got != 0 || len(p.runs) != 0 {
		t.Errorf("counted %d runs and started %v, want none", got, p.runs)
	}
}

func TestFailedRunKeepsCLI(t *testing.T) {
	for name, fail := range map[string]func(*twoPlans){
		"agent fails": func(p *twoPlans) { p.result.ExitCode = 1 },
		"not started": func(p *twoPlans) { p.runErr = runner.ErrNotStarted },
	} {
		t.Run(name, func(t *testing.T) {
			p := newTwoPlans(t)
			fail(p)
			for range 2 {
				if rec, err := p.dispatch(); err != nil || rec.Status != "failed" || rec.CLI != "claude" {
					t.Errorf("Dispatch() = %+v, %v, want a failed run on claude", rec, err)
				}
			}
			if len(p.runs) != 2 || len(p.checks) != 0 {
				t.Errorf("runs = %v, checks = %v, want one run on claude for each dispatch", p.runs, p.checks)
			}
		})
	}
}

func TestInvalidCLIIsNotSkipped(t *testing.T) {
	p := newTwoPlans(t)
	p.Config.Agents["worker"].CLIs[0].Model = "claude-nosuch"
	if _, err := p.dispatch(); !errors.Is(err, errInvalidRequest) || len(p.runs) != 0 {
		t.Errorf("Dispatch() = %v with runs %v, want errInvalidRequest and none", err, p.runs)
	}
}

func TestOverriddenCommandOnlyTriesFirstCLI(t *testing.T) {
	p := newTwoPlans(t)
	reportClaude(t, p.Server, 61)
	_, err := p.Dispatch(p.ctx, DispatchRequest{Agent: "worker", Command: []string{"claude", "-p", "hi"}})
	if !errors.Is(err, ErrUsageLimitReached) || len(p.checks) != 0 || len(p.runs) != 0 {
		t.Errorf("Dispatch() = %v with checks %v and runs %v, want ErrUsageLimitReached and none", err, p.checks, p.runs)
	}
}

func TestScheduledRunLogsCLI(t *testing.T) {
	p := newTwoPlans(t)
	reportClaude(t, p.Server, 61)
	p.runScheduled(p.ctx, "worker")
	for line := range strings.Lines(p.log.String()) {
		if strings.Contains(line, "scheduled run completed") && strings.Contains(line, "cli=agy") {
			return
		}
	}
	t.Errorf("log = %s, want the completed run with cli=agy", p.log.String())
}

func TestInteractiveUsesNextCLI(t *testing.T) {
	limit := &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 60}
	limited := fleet.CLI{Image: "ghcr.io/example/limited", UsageLimit: limit}
	unlimited := fleet.CLI{Image: "ghcr.io/example/unlimited"}
	roomy := fleet.CLI{Image: "ghcr.io/example/roomy", UsageLimit: &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 90}}
	agy := fleet.CLI{Image: "ghcr.io/example/agy", CLI: "agy", Command: []string{"agy", "-p"}}
	limitedAgy := agy
	limitedAgy.UsageLimit = &fleet.UsageLimit{Plan: usage.PlanGoogle, MaxPercent: 60}
	for name, tc := range map[string]struct {
		clis []fleet.CLI
		// resume is the CLI of a saved session, "none" for one saved without it, empty for a new session.
		resume string
		image  string
		want   error
		text   string
	}{
		"new":                         {clis: []fleet.CLI{limited, unlimited}, image: "ghcr.io/example/unlimited"},
		"new, next isn't interactive": {clis: []fleet.CLI{limited, agy}, want: errInvalidRequest, text: "claude plan has used 61%"},
		"resumed":                     {clis: []fleet.CLI{limitedAgy, limited, unlimited}, resume: "claude", image: "ghcr.io/example/unlimited"},
		"resumed at its limit":        {clis: []fleet.CLI{limited, agy}, resume: "claude", want: ErrUsageLimitReached},
		"resumed without its CLI":     {clis: []fleet.CLI{agy}, resume: "claude", want: errInvalidRequest, text: "no longer has"},
		"saved without a CLI":         {clis: []fleet.CLI{roomy, limited}, resume: "none", image: "ghcr.io/example/roomy"},
		"saved without one, at limit": {clis: []fleet.CLI{limited, unlimited}, resume: "none", want: ErrUsageLimitReached},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &terminalRunner{}
				s := newInteractiveServer(t, r)
				req := InteractiveRequest{Agent: "claude", Repo: "app", Label: "fix"}
				if tc.resume != "" {
					if _, err := s.DispatchInteractive(t.Context(), req); err != nil {
						t.Fatal(err)
					}
					r.exit("session:1")
					waitEnded(t, s, "claude")
					is, err := s.loadInteractive("claude", "fix")
					if err != nil || is.CLI != "claude" {
						t.Fatalf("saved session = %+v, %v, want its CLI", is, err)
					}
					if tc.resume == "none" {
						is.CLI = ""
						if err := s.saveInteractive(is); err != nil {
							t.Fatal(err)
						}
					}
					req = InteractiveRequest{Agent: "claude", Resume: "fix"}
				}
				before := len(r.reqs)
				agent := s.Config.Agents["claude"]
				agent.CLIs = tc.clis
				s.Config.Agents["claude"] = agent
				reportClaude(t, s, 61)

				rec, err := s.DispatchInteractive(t.Context(), req)
				if tc.want != nil {
					if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) || len(r.reqs) != before {
						t.Errorf("DispatchInteractive() = %v after %d new runs, want %v with %q and none", err, len(r.reqs)-before, tc.want, tc.text)
					}
					if tc.want == errInvalidRequest && errors.Is(err, ErrUsageLimitReached) {
						t.Errorf("DispatchInteractive() = %v, want no ErrUsageLimitReached", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := r.last().Image; got != tc.image || rec.CLI != "claude" {
					t.Errorf("image = %q, cli = %q, want %q on claude", got, rec.CLI, tc.image)
				}
				r.exit(rec.SessionID)
				waitEnded(t, s, "claude")
			})
		})
	}
}

func TestPickedUpRunKeepsCLI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestartFixture(t)
		f.change = func(a *fleet.Agent) {
			a.CLIs[0].UsageLimit = &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 60}
			a.CLIs = append(a.CLIs, fleet.CLI{Image: "ghcr.io/example/agy", CLI: "agy", Command: []string{"agy", "-p"}})
		}
		s, ctx, _ := f.start()
		reportClaude(t, s, 61)
		f.run(ctx, s, 7)

		reportClaude(t, s, 10)
		s, _, _ = f.start()
		if got := f.record(s).CLI; got != "agy" {
			t.Errorf("picked-up run's cli = %q, want agy", got)
		}
		f.host.set(func() { clear(f.host.containers) })
		f.host.ended["block:session:1"] <- 0
		waitEnded(t, s, "claude")
		for _, msg := range []string{"picked up run after a restart", "picked-up run completed"} {
			var logged bool
			for line := range strings.Lines(f.log.String()) {
				logged = logged || strings.Contains(line, msg) && strings.Contains(line, "cli=agy")
			}
			if !logged {
				t.Errorf("log = %s, want %q with cli=agy", f.log.String(), msg)
			}
		}
	})
}

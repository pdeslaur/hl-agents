package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// newPauseServer returns a server whose "worker" agent has one attempt a day on issue 7, with its clock at *now.
func newPauseServer(t *testing.T, r runner.Runner, now *time.Time) (*Server, *quota.Store) {
	t.Helper()
	iss := &reconcile.Issue{Number: 7, Title: "Fix it"}
	src := &fakeSource{item: &reconcile.WorkItem{
		Repo: "example/app", Label: "issue-7", Branch: "agent/issue-7", Issue: iss, Data: iss,
	}}
	agent := testAgent()
	agent.DailyAttempts = 1
	agent.STSIdentity = "worker"
	agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: "agent"}}
	agent.Prompt = "Fix #{{.Issue.Number}}."
	s := newTestServer(t, t.TempDir(), "worker", agent)
	s.Runner = r
	s.GitHubAuth = &fakeMinter{token: "ghs_test"}
	s.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) { return src, nil }
	s.now = func() time.Time { return *now }
	return s, s.Quotas
}

const issueAttempt = "worker example/app issue-7"

func TestSetupFailureGivesAttemptBack(t *testing.T) {
	notStarted := fmt.Errorf("container didn't start: podman exited 125: %w", runner.ErrNotStarted)
	for _, tc := range []struct {
		name  string
		setup func(*Server, *fakeRunner)
	}{
		{name: "token", setup: func(s *Server, _ *fakeRunner) {
			s.GitHubAuth = &fakeMinter{err: errors.New("octo-sts 403")}
		}},
		{name: "work folder", setup: func(s *Server, _ *fakeRunner) {
			// Without a token or repo checkout, the run makes its own folder.
			a := s.Config.Agents["worker"]
			a.STSIdentity = ""
			s.Config.Agents["worker"] = a
			file := filepath.Join(filepath.Dir(s.Config.WorkDir), "file")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				panic(err)
			}
			s.Config.WorkDir = file
		}},
		{name: "container", setup: func(_ *Server, r *fakeRunner) {
			r.result = runner.RunResult{SessionID: "session:1", ExitCode: 125}
			r.err = notStarted
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			fr := &fakeRunner{}
			s, qs := newPauseServer(t, fr, &now)
			tc.setup(s, fr)

			rec, err := s.Reconcile(context.Background(), "worker", false)
			if err != nil || rec == nil || rec.Status != "failed" {
				t.Fatalf("Reconcile = %+v, %v; want a failed run", rec, err)
			}
			counts := qs.Counts()
			if counts[issueAttempt] != 0 {
				t.Errorf("attempts used = %d, want 0", counts[issueAttempt])
			}
			if got := runsCounted(s, "worker"); got != 1 {
				t.Errorf("counted %d runs, want 1", got)
			}
			pause, ok := s.paused("worker")
			if !ok || !pause.Until.Equal(now.Add(10*time.Minute)) || pause.Failures != 1 {
				t.Fatalf("pause = %+v, %v; want 10 minutes after 1 failure", pause, ok)
			}
			if want := "issue-7: " + rec.Error; pause.Reason != want {
				t.Errorf("pause reason = %q, want %q", pause.Reason, want)
			}
		})
	}
}

func TestAgentFailureStillCountsAttempt(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	fr := &fakeRunner{result: runner.RunResult{SessionID: "session:1", ExitCode: 1}}
	s, qs := newPauseServer(t, fr, &now)

	rec, err := s.Reconcile(context.Background(), "worker", false)
	if err != nil || rec == nil || rec.Status != "failed" {
		t.Fatalf("Reconcile = %+v, %v; want a failed run", rec, err)
	}
	if got := qs.Counts()[issueAttempt]; got != 1 {
		t.Errorf("attempts used = %d, want 1", got)
	}
	if pause, ok := s.paused("worker"); ok {
		t.Errorf("agent paused after it started: %+v", pause)
	}
}

func TestPauseGrowsAndClears(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	fr := &fakeRunner{
		result: runner.RunResult{SessionID: "session:1", ExitCode: 125},
		err:    fmt.Errorf("container didn't start: %w", runner.ErrNotStarted),
	}
	s, qs := newPauseServer(t, fr, &now)
	ctx := context.Background()

	if _, err := s.Reconcile(ctx, "worker", false); err != nil {
		t.Fatal(err)
	}
	if pause, _ := s.paused("worker"); !pause.Until.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("first pause until %v, want 10 minutes", pause.Until)
	}

	// A schedule doesn't start the agent while it's paused.
	s.runScheduled(ctx, "worker")
	if got := runsCounted(s, "worker"); got != 1 {
		t.Fatalf("runs after a paused schedule = %d, want 1", got)
	}

	// A manual reconcile does, and its failure doubles the pause.
	if _, err := s.Reconcile(ctx, "worker", false); err != nil {
		t.Fatal(err)
	}
	if got := runsCounted(s, "worker"); got != 2 {
		t.Fatalf("runs after a manual reconcile = %d, want 2", got)
	}
	if pause, _ := s.paused("worker"); !pause.Until.Equal(now.Add(20*time.Minute)) || pause.Failures != 2 {
		t.Fatalf("second pause = %+v, want 20 minutes after 2 failures", pause)
	}

	w := httptest.NewRecorder()
	s.Handler(ctx).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agents", nil))
	var agents map[string]AgentStatus
	if err := json.Unmarshal(w.Body.Bytes(), &agents); err != nil {
		t.Fatal(err)
	}
	if p := agents["worker"].Paused; p == nil || p.Failures != 2 || p.Reason == "" {
		t.Fatalf("GET /agents paused = %+v", p)
	}

	// Once the pause is over, the schedule runs, and a run that starts clears it.
	now = now.Add(20 * time.Minute)
	fr.result, fr.err = runner.RunResult{SessionID: "session:2"}, nil
	s.runScheduled(ctx, "worker")
	if got := runsCounted(s, "worker"); got != 3 {
		t.Fatalf("runs after the pause = %d, want 3", got)
	}
	if _, ok := s.pauses.byAgent["worker"]; ok {
		t.Fatal("pause kept after a run that started")
	}
	if got := qs.Counts()[issueAttempt]; got != 1 {
		t.Errorf("attempts used = %d, want 1", got)
	}
}

func TestPausesGrowEndAndClear(t *testing.T) {
	var p pauses
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if got, ok := p.current("worker", now); ok {
		t.Fatalf("pause before any failure = %+v, want none", got)
	}

	p.fail("worker", 0, "no token", now)
	want := Pause{Until: now.Add(10 * time.Minute), Reason: "no token", Failures: 1}
	if got, ok := p.current("worker", now); !ok || got != want {
		t.Errorf("first pause = %+v, %v; want %+v", got, ok, want)
	}
	if got, ok := p.current("other", now); ok {
		t.Errorf("pause of another agent = %+v, want none", got)
	}

	now = want.Until
	if got, ok := p.current("worker", now); ok {
		t.Errorf("pause at its end = %+v, want none", got)
	}

	// A pause that's over still counts towards the next one.
	want = Pause{Until: now.Add(20 * time.Minute), Reason: "no clone", Failures: 2}
	if got := p.fail("worker", 1, "no clone", now); got != want {
		t.Errorf("second pause = %+v, want %+v", got, want)
	}

	// One that was going when the second failed.
	want.Until, want.Reason = now.Add(21*time.Minute), "no mirror"
	if got := p.fail("worker", 1, "no mirror", now.Add(time.Minute)); got != want {
		t.Errorf("pause after a second failure at once = %+v, want %+v", got, want)
	}

	p.clear("worker")
	if got, ok := p.current("worker", now); ok {
		t.Errorf("pause after clear = %+v, want none", got)
	}
	if got := p.fail("worker", 0, "no token", now); got.Failures != 1 {
		t.Errorf("failures after clear = %d, want 1", got.Failures)
	}
}

func TestPauseFor(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		1:  10 * time.Minute,
		2:  20 * time.Minute,
		3:  40 * time.Minute,
		4:  80 * time.Minute,
		5:  2 * time.Hour,
		50: 2 * time.Hour,
	} {
		if got := pauseFor(failures); got != want {
			t.Errorf("pauseFor(%d) = %v, want %v", failures, got, want)
		}
	}
}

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

// newPauseServer returns a server whose "worker" agent has one attempt a day
// on issue 7, with its clock at *now.
func newPauseServer(t *testing.T, r runner.Runner, now *time.Time) (*Server, *quota.Store) {
	t.Helper()
	dir := t.TempDir()
	qs, err := quota.Open(filepath.Join(dir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	iss := &reconcile.Issue{Number: 7, Title: "Fix it"}
	src := &fakeSource{item: &reconcile.WorkItem{
		Repo: "example/app", Label: "issue-7", Branch: "agent/issue-7", Issue: iss, Data: iss,
	}}
	return &Server{
		Config: fleet.Config{
			WorkDir: filepath.Join(dir, "work"),
			Agents: map[string]fleet.Agent{
				"worker": {
					CLIs:          []fleet.CLI{{Image: "ghcr.io/example/agent-claude:latest"}},
					Repos:         []string{"example/app"},
					DailyCap:      10,
					DailyAttempts: 1,
					STSIdentity:   "worker",
					Trigger:       &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "agent"}},
					Prompt:        "Fix #{{.Issue.Number}}.",
				},
			},
		},
		Runner:     r,
		Quotas:     qs,
		GitHubAuth: &fakeMinter{token: "ghs_test"},
		SourceFor:  func(*fleet.Trigger) (reconcile.Source, error) { return src, nil },
		now:        func() time.Time { return *now },
	}, qs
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
			if counts["worker"] != 1 {
				t.Errorf("dailyCap count = %d, want 1", counts["worker"])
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
	if got := qs.Counts()["worker"]; got != 1 {
		t.Fatalf("runs after a paused schedule = %d, want 1", got)
	}

	// A manual reconcile does, and its failure doubles the pause.
	if _, err := s.Reconcile(ctx, "worker", false); err != nil {
		t.Fatal(err)
	}
	if got := qs.Counts()["worker"]; got != 2 {
		t.Fatalf("runs after a manual reconcile = %d, want 2", got)
	}
	if pause, _ := s.paused("worker"); !pause.Until.Equal(now.Add(20*time.Minute)) || pause.Failures != 2 {
		t.Fatalf("second pause = %+v, want 20 minutes after 2 failures", pause)
	}

	// GET /agents shows it.
	w := httptest.NewRecorder()
	s.Handler(ctx).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/agents", nil))
	var agents map[string]AgentStatus
	if err := json.Unmarshal(w.Body.Bytes(), &agents); err != nil {
		t.Fatal(err)
	}
	if p := agents["worker"].Paused; p == nil || p.Failures != 2 || p.Reason == "" {
		t.Fatalf("GET /agents paused = %+v", p)
	}

	// Once the pause is over, the schedule runs, and a run that starts
	// clears it.
	now = now.Add(20 * time.Minute)
	fr.result, fr.err = runner.RunResult{SessionID: "session:2"}, nil
	s.runScheduled(ctx, "worker")
	if got := qs.Counts()["worker"]; got != 3 {
		t.Fatalf("runs after the pause = %d, want 3", got)
	}
	if _, ok := s.pauses["worker"]; ok {
		t.Fatal("pause kept after a run that started")
	}
	if got := qs.Counts()[issueAttempt]; got != 1 {
		t.Errorf("attempts used = %d, want 1", got)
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

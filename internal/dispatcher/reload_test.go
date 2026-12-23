package dispatcher

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type blockingRunner struct {
	started  chan context.Context
	release  chan struct{}
	finished chan struct{}

	mu            sync.Mutex
	active        int
	maxConcurrent int
	images        []string
}

func newBlockingRunner() *blockingRunner {
	return &blockingRunner{
		started:  make(chan context.Context, 8),
		release:  make(chan struct{}),
		finished: make(chan struct{}, 8),
	}
}

func (r *blockingRunner) Run(ctx context.Context, req runner.RunRequest) (runner.RunResult, error) {
	r.mu.Lock()
	r.active++
	if r.active > r.maxConcurrent {
		r.maxConcurrent = r.active
	}
	r.images = append(r.images, req.Image)
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
		select {
		case r.finished <- struct{}{}:
		default:
		}
	}()

	select {
	case r.started <- ctx:
	case <-ctx.Done():
		return runner.RunResult{}, ctx.Err()
	}
	select {
	case <-r.release:
		return runner.RunResult{}, ctx.Err()
	case <-ctx.Done():
		return runner.RunResult{}, ctx.Err()
	}
}

func (r *blockingRunner) stats() (calls, maxConcurrent int, images []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.images), r.maxConcurrent, append([]string(nil), r.images...)
}

type blockingSource struct {
	entered chan context.Context
	release chan struct{}

	mu            sync.Mutex
	active        int
	maxConcurrent int
	calls         int
}

func (s *blockingSource) Next(ctx context.Context, _ []string, _ reconcile.TokenFunc, _ reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	s.mu.Lock()
	s.calls++
	s.active++
	if s.active > s.maxConcurrent {
		s.maxConcurrent = s.active
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()

	select {
	case s.entered <- ctx:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-s.release:
		return nil, ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *blockingSource) stats() (calls, maxConcurrent int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.maxConcurrent
}

func TestUpdateAgentsReconcilesSchedulers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	agent := testAgent()
	agent.Schedule = "1h"
	srv := newTestServer(t, t.TempDir(), "a", agent)
	srv.StartScheduler(ctx)

	srv.schedules.mu.Lock()
	if got := len(srv.schedules.loops); got != 1 || srv.schedules.loops["a"].interval != time.Hour {
		srv.schedules.mu.Unlock()
		t.Fatalf("initial schedulers = %+v", srv.schedules.loops)
	}
	srv.schedules.mu.Unlock()

	// Update: change a's schedule, add scheduled b, add unscheduled c.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{
		"a": {CLIs: []fleet.CLI{{Image: "img"}}, Schedule: "30m"},
		"b": {CLIs: []fleet.CLI{{Image: "img"}}, Schedule: "2h"},
		"c": {CLIs: []fleet.CLI{{Image: "img"}}},
	})

	srv.schedules.mu.Lock()
	if len(srv.schedules.loops) != 2 || srv.schedules.loops["a"].interval != 30*time.Minute || srv.schedules.loops["b"].interval != 2*time.Hour {
		srv.schedules.mu.Unlock()
		t.Fatalf("updated schedulers = %+v", srv.schedules.loops)
	}
	srv.schedules.mu.Unlock()

	// Remove a and b: all schedulers stop, c stays present.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{
		"c": {CLIs: []fleet.CLI{{Image: "img"}}},
	})

	srv.schedules.mu.Lock()
	defer srv.schedules.mu.Unlock()
	if len(srv.schedules.loops) != 0 {
		t.Fatalf("schedulers after removal = %+v, want empty", srv.schedules.loops)
	}
	if _, ok := srv.Config.Agents["c"]; !ok || len(srv.Config.Agents) != 1 {
		t.Fatalf("agents after removal = %+v", srv.Config.Agents)
	}
}

func TestUpdateAgentsKeepsRunningScheduledRun(t *testing.T) {
	tests := []struct {
		name         string
		updated      map[string]fleet.Agent
		expectSecond bool
	}{
		{
			name: "change schedule",
			updated: map[string]fleet.Agent{
				"a": {CLIs: []fleet.CLI{{Image: "ghcr.io/example/agent:v2"}}, TTL: "10m", DailyCap: 10, DailyAttempts: 2, Schedule: "5m"},
			},
			expectSecond: true,
		},
		{
			name: "remove schedule",
			updated: map[string]fleet.Agent{
				"a": {CLIs: []fleet.CLI{{Image: "ghcr.io/example/agent:v2"}}, TTL: "10m", DailyCap: 10, DailyAttempts: 2},
			},
		},
		{
			name:    "remove agent",
			updated: map[string]fleet.Agent{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				br := newBlockingRunner()
				agent := testAgent()
				agent.CLIs[0].Image = "ghcr.io/example/agent:v1"
				agent.Schedule = "10m"
				srv := newTestServer(t, t.TempDir(), "a", agent)
				srv.Runner = br
				// A run may still be ending when the test's folder is removed.
				srv.Config.StateDir, srv.Quotas = "", nil
				srv.StartScheduler(ctx)

				time.Sleep(10 * time.Minute)
				synctest.Wait()
				var runCtx context.Context
				select {
				case runCtx = <-br.started:
				default:
					t.Fatal("first scheduled run never started")
				}

				srv.UpdateAgents(ctx, tc.updated)

				// Wait past the new/old interval while the first run is still blocked.
				time.Sleep(30 * time.Minute)
				synctest.Wait()
				if err := runCtx.Err(); err != nil {
					t.Fatalf("in-flight run context was cancelled after UpdateAgents: %v", err)
				}
				if calls, maxC, _ := br.stats(); calls != 1 || maxC != 1 {
					t.Fatalf("while first run blocked: calls=%d maxConcurrent=%d, want 1 and 1", calls, maxC)
				}

				close(br.release)
				synctest.Wait()
				select {
				case <-br.finished:
				default:
					t.Fatal("first scheduled run never finished")
				}

				if tc.expectSecond {
					time.Sleep(5 * time.Minute)
					synctest.Wait()
					select {
					case <-br.started:
					default:
						t.Fatal("second scheduled run never started under new schedule")
					}
					select {
					case <-br.finished:
					default:
						t.Fatal("second scheduled run never finished")
					}
					cancel()

					calls, maxC, images := br.stats()
					if maxC != 1 {
						t.Fatalf("maxConcurrent = %d, want 1", maxC)
					}
					if calls < 2 || images[0] != "ghcr.io/example/agent:v1" || images[1] != "ghcr.io/example/agent:v2" {
						t.Fatalf("images = %v, want [v1 v2 ...]", images)
					}
				} else {
					waitEnded(t, srv, "a")
					time.Sleep(30 * time.Minute)
					synctest.Wait()
					cancel()
					if calls, maxC, images := br.stats(); calls != 1 || maxC != 1 || images[0] != "ghcr.io/example/agent:v1" {
						t.Fatalf("after removal: calls=%d maxConcurrent=%d images=%v, want 1, 1, [v1]", calls, maxC, images)
					}
				}

				runs := srv.runs.list()
				firstStatus := runs[len(runs)-1].Status
				if firstStatus != "succeeded" {
					t.Fatalf("first run status = %q, want succeeded", firstStatus)
				}
			})
		})
	}
}

func TestSchedulerShutdownCancelsRunningScheduledRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())

		br := newBlockingRunner()
		agent := testAgent()
		agent.CLIs[0].Image = "ghcr.io/example/agent:v1"
		agent.Schedule = "10m"
		srv := newTestServer(t, t.TempDir(), "a", agent)
		srv.Runner = br
		// A run may still be ending when the test's folder is removed.
		srv.Config.StateDir, srv.Quotas = "", nil
		srv.StartScheduler(ctx)

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		var runCtx context.Context
		select {
		case runCtx = <-br.started:
		default:
			cancel()
			t.Fatal("scheduled run never started")
		}

		cancel()
		synctest.Wait()
		select {
		case <-runCtx.Done():
		default:
			t.Fatal("in-flight run context was not cancelled on scheduler shutdown")
		}
		select {
		case <-br.finished:
		default:
			t.Fatal("scheduled run did not exit after shutdown")
		}
	})
}

func TestUpdateAgentsNoConcurrentSweepDuringTriggerPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		bs := &blockingSource{
			entered: make(chan context.Context, 8),
			release: make(chan struct{}),
		}
		agent := testAgent()
		agent.CLIs[0].Image = "ghcr.io/example/agent:v1"
		agent.Schedule = "10m"
		agent.Prompt = "do work"
		agent.Trigger = &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "ready"}}
		srv := newTestServer(t, t.TempDir(), "a", agent)
		srv.SourceFor = func(*fleet.Trigger) (reconcile.Source, error) { return bs, nil }
		srv.StartScheduler(ctx)

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		var pollCtx context.Context
		select {
		case pollCtx = <-bs.entered:
		default:
			t.Fatal("first trigger poll never started")
		}

		// Change schedule while the first sweep is still polling its trigger.
		srv.UpdateAgents(ctx, map[string]fleet.Agent{
			"a": {
				CLIs:          []fleet.CLI{{Image: "ghcr.io/example/agent:v2"}},
				TTL:           "10m",
				DailyCap:      10,
				DailyAttempts: 2,
				Schedule:      "5m",
				Prompt:        "do work",
				Trigger:       &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "ready"}},
			},
		})

		time.Sleep(30 * time.Minute)
		synctest.Wait()
		if err := pollCtx.Err(); err != nil {
			t.Fatalf("trigger poll context was cancelled after UpdateAgents: %v", err)
		}
		if calls, maxC := bs.stats(); calls != 1 || maxC != 1 {
			t.Fatalf("while poll blocked: calls=%d maxConcurrent=%d, want 1 and 1", calls, maxC)
		}

		close(bs.release)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		select {
		case <-bs.entered:
		default:
			t.Fatal("next trigger poll never started under new schedule")
		}
		cancel()

		if _, maxC := bs.stats(); maxC != 1 {
			t.Fatalf("maxConcurrent trigger polls = %d, want 1", maxC)
		}
	})
}

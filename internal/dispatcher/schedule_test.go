package dispatcher

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// slowRunner records when each run starts and ends and takes delay to finish.
type slowRunner struct {
	delay time.Duration

	mu     sync.Mutex
	starts []time.Time
	ends   []time.Time
}

func (r *slowRunner) Run(_ context.Context, _ runner.RunRequest) (runner.RunResult, error) {
	r.mu.Lock()
	r.starts = append(r.starts, time.Now())
	r.mu.Unlock()
	time.Sleep(r.delay)
	r.mu.Lock()
	r.ends = append(r.ends, time.Now())
	r.mu.Unlock()
	return runner.RunResult{}, nil
}

func (r *slowRunner) snapshot() (starts, ends []time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.starts...), append([]time.Time(nil), r.ends...)
}

func TestScheduleLoopWaitsFullIntervalAfterSlowRun(t *testing.T) {
	const interval = 50 * time.Millisecond
	fr := &slowRunner{delay: 3 * interval}
	srv := &Server{
		Config: fleet.Config{
			WorkDir: filepath.Join(t.TempDir(), "work"),
			Agents: map[string]fleet.Agent{
				"slow": {CLIs: []fleet.CLI{{Image: "img"}}, TTL: "10m"},
			},
		},
		Runner: fr,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		srv.runScheduleLoop(ctx, ctx, "slow", interval)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if starts, _ := fr.snapshot(); len(starts) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("second scheduled run never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	starts, ends := fr.snapshot()
	if gap := starts[1].Sub(ends[0]); gap < interval*8/10 {
		t.Fatalf("second run started %v after the first finished, want about %v", gap, interval)
	}
}

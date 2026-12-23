package dispatcher

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// scheduleRuns records when runs of one agent start and end, from when it was
// made. Each takes delay.
type scheduleRuns struct {
	began       time.Time
	delay       time.Duration
	starts      []time.Duration
	ends        []time.Duration
	interrupted int
}

func (r *scheduleRuns) run(ctx context.Context, _ string) {
	r.starts = append(r.starts, time.Since(r.began))
	select {
	case <-time.After(r.delay):
	case <-ctx.Done():
		r.interrupted++
	}
	r.ends = append(r.ends, time.Since(r.began))
}

func notRunning(string) bool { return false }

func TestSchedulesWaitFullIntervalAfterSlowRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 5 * time.Minute
		runs := &scheduleRuns{began: time.Now(), delay: 3 * interval}
		s := schedules{isRunning: notRunning, run: runs.run}
		s.update(t.Context(), map[string]time.Duration{"slow": interval})

		time.Sleep(interval + runs.delay + interval)
		synctest.Wait()

		if len(runs.starts) != 2 {
			t.Fatalf("%d scheduled runs started, want 2", len(runs.starts))
		}
		if gap := runs.starts[1] - runs.ends[0]; gap != interval {
			t.Fatalf("second run started %v after the first finished, want %v", gap, interval)
		}
	})
}

func TestSchedulesUpdateDuringRun(t *testing.T) {
	const old = 10 * time.Minute
	for _, tt := range []struct {
		name    string
		updates []map[string]time.Duration
		starts  []time.Duration
	}{
		{"change", []map[string]time.Duration{{"a": 5 * time.Minute}}, []time.Duration{old, 70 * time.Minute}},
		{"remove", []map[string]time.Duration{{}}, []time.Duration{old}},
		{"remove and add again", []map[string]time.Duration{{}, {"a": old}}, []time.Duration{old, 75 * time.Minute}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// The first run is from 10m to 67m.
				runs := &scheduleRuns{began: time.Now(), delay: 57 * time.Minute}
				s := schedules{isRunning: notRunning, run: runs.run}
				s.update(t.Context(), map[string]time.Duration{"a": old})

				time.Sleep(15 * time.Minute)
				for _, intervals := range tt.updates {
					s.update(t.Context(), intervals)
				}
				time.Sleep(65 * time.Minute)
				synctest.Wait()

				if !slices.Equal(runs.starts, tt.starts) {
					t.Errorf("runs started after %v, want %v", runs.starts, tt.starts)
				}
				if want := []time.Duration{67 * time.Minute}; !slices.Equal(runs.ends, want) || runs.interrupted != 0 {
					t.Errorf("runs ended after %v, %d interrupted, want %v and none", runs.ends, runs.interrupted, want)
				}
			})
		})
	}
}

func TestSchedulesSkipAgentThatIsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runs := &scheduleRuns{began: time.Now()}
		// A run that no schedule started, until 15m.
		isRunning := func(string) bool { return time.Since(runs.began) < 15*time.Minute }
		s := schedules{isRunning: isRunning, run: runs.run}
		s.update(t.Context(), map[string]time.Duration{"a": 10 * time.Minute})

		time.Sleep(25 * time.Minute)
		synctest.Wait()
		if want := []time.Duration{20 * time.Minute}; !slices.Equal(runs.starts, want) {
			t.Errorf("runs started after %v, want %v", runs.starts, want)
		}
	})
}

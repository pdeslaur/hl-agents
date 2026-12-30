package workqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fixture runs a queue whose work goes on until the test finishes it.
type fixture struct {
	t       *testing.T
	path    string
	q       *Queue
	results map[string]chan error
	stop    func()

	mu      sync.Mutex
	started []string
}

// newFixture opens a queue that doesn't run yet. Call it in a synctest bubble.
func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, path: filepath.Join(t.TempDir(), "workqueue.json"), results: map[string]chan error{}}
	f.open()
	return f
}

func (f *fixture) open() {
	f.t.Helper()
	q, err := Open(f.path)
	if err != nil {
		f.t.Fatalf("Open() error = %v", err)
	}
	f.q = q
}

func (f *fixture) run() {
	ctx, cancel := context.WithCancel(f.t.Context())
	starts := make(chan string)
	stopped := make(chan struct{})
	for _, agent := range []string{"a", "b"} {
		for _, key := range []string{"1", "2", "3"} {
			f.results[agent+key] = make(chan error, 1)
		}
	}
	results := f.results
	go func() {
		defer close(starts)
		f.q.Run(ctx, func(ctx context.Context, key WorkKey, _ int) error {
			name := key.Agent + key.Key
			starts <- name
			select {
			case err := <-results[name]:
				return err
			case <-ctx.Done():
				return nil
			}
		})
	}()
	go func() {
		defer close(stopped)
		for name := range starts {
			f.mu.Lock()
			f.started = append(f.started, name)
			f.mu.Unlock()
		}
	}()
	f.stop = func() {
		cancel()
		<-stopped
	}
	f.t.Cleanup(f.stop)
}

func (f *fixture) enqueue(name string, priority int) {
	f.t.Helper()
	if err := f.q.Enqueue(WorkKey{Agent: name[:1], Source: "test", Key: name[1:]}, priority); err != nil {
		f.t.Fatalf("Enqueue(%s) error = %v", name, err)
	}
	time.Sleep(time.Millisecond) // so that no two keys are equally old
}

func postponeBy(d time.Duration) error { return RequeueAt(time.Now().Add(d)) }

func (f *fixture) finish(name string, err error) {
	f.results[name] <- err
}

// checkStarted checks which work started since the last check, in order.
func (f *fixture) checkStarted(want ...string) {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.started, want) {
		f.t.Fatalf("started work = %q, want %q", f.started, want)
	}
	f.started = nil
}

func TestKeyWaitsOnceWithHighestPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 0)
		f.enqueue("a2", 1)
		f.enqueue("a1", 2)
		f.enqueue("a1", 0)
		f.run()
		f.checkStarted("a1")
		f.finish("a1", nil)
		f.checkStarted("a2")
		f.finish("a2", nil)
		f.checkStarted()
	})
}

func TestOldestGoesFirstWithinPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a3", 0)
		f.enqueue("a1", 0)
		f.enqueue("a2", 5)
		f.enqueue("a3", 0) // finding it again doesn't move it back
		f.run()
		f.checkStarted("a2")
		f.finish("a2", nil)
		f.checkStarted("a3")
		f.finish("a3", nil)
		f.checkStarted("a1")
	})
}

func TestKeyFoundWhileProcessedGetsAnotherTurn(t *testing.T) {
	for name, result := range map[string]func() error{
		"done":      func() error { return nil },
		"failed":    func() error { return errors.New("broken") },
		"postponed": func() error { return postponeBy(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				f.q.SetLimits(map[string]int{"a": 2})
				f.run()
				f.enqueue("a1", 0)
				f.enqueue("a1", 0)
				f.enqueue("a1", 0)
				f.checkStarted("a1")
				f.finish("a1", result())
				f.checkStarted("a1")
				f.finish("a1", nil)
				time.Sleep(2 * time.Hour)
				f.checkStarted()
			})
		})
	}
}

func TestFailedWorkIsDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.checkStarted("a1")
		f.finish("a1", errors.New("broken"))
		time.Sleep(24 * time.Hour)
		f.checkStarted()
	})
}

func TestPostponedWorkWaitsWithoutBlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 5)
		f.enqueue("a2", 0)
		f.checkStarted("a1")
		f.finish("a1", fmt.Errorf("agent paused: %w", postponeBy(time.Hour)))
		f.checkStarted("a2")
		f.finish("a2", nil)
		time.Sleep(time.Hour - time.Second)
		f.checkStarted()
		time.Sleep(time.Second)
		f.checkStarted("a1")
	})
}

func TestPostponedKeysStartWhenEachIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		start := time.Now()
		f.enqueue("a1", 0)
		f.checkStarted("a1")
		f.finish("a1", RequeueAt(start.Add(2*time.Hour)))
		f.enqueue("b1", 0)
		f.checkStarted("b1")
		f.finish("b1", RequeueAt(start.Add(10*time.Minute)))

		time.Sleep(time.Until(start.Add(10*time.Minute - time.Second)))
		f.checkStarted()
		time.Sleep(time.Second)
		f.checkStarted("b1")
		f.finish("b1", nil)
		time.Sleep(time.Until(start.Add(2*time.Hour - time.Second)))
		f.checkStarted()
		time.Sleep(time.Second)
		f.checkStarted("a1")
	})
}

func TestFindingPostponedWorkBringsItForward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.checkStarted("a1")
		f.finish("a1", postponeBy(time.Hour))
		f.checkStarted()
		f.enqueue("a1", 0)
		f.checkStarted("a1")
		f.finish("a1", nil)
		time.Sleep(2 * time.Hour)
		f.checkStarted()
	})
}

func TestLimitPerAgent(t *testing.T) {
	for name, tt := range map[string]struct {
		limits map[string]int
		want   []string
	}{
		"not set":   {nil, []string{"a1", "b1"}},
		"zero":      {map[string]int{"a": 0}, []string{"a1", "b1"}},
		"different": {map[string]int{"a": 2, "b": 1}, []string{"a1", "a2", "b1"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				f.q.SetLimits(tt.limits)
				f.run()
				for _, name := range []string{"a1", "a2", "a3", "b1", "b2"} {
					f.enqueue(name, 0)
				}
				f.checkStarted(tt.want...)
			})
		})
	}
}

func TestLimitChangesWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		for _, name := range []string{"a1", "a2", "a3"} {
			f.enqueue(name, 0)
		}
		f.checkStarted("a1")
		f.q.SetLimits(map[string]int{"a": 2})
		f.checkStarted("a2")

		f.q.SetLimits(map[string]int{"a": 1})
		f.finish("a1", nil)
		f.checkStarted()
		f.finish("a2", nil)
		f.checkStarted("a3")
	})
}

func TestRestartKeepsWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.finish("a1", postponeBy(time.Hour))
		f.enqueue("a2", 1)
		f.enqueue("a3", 0)
		f.enqueue("b1", 0)
		f.finish("b1", nil)
		f.checkStarted("a1", "a2", "b1")

		f.stop() // a2 returns nil because of it
		f.open()
		f.run()
		f.checkStarted("a2")
		f.finish("a2", nil)
		f.checkStarted("a3")
		f.finish("a3", nil)
		f.checkStarted()
		time.Sleep(time.Hour)
		f.checkStarted("a1")
	})
}

func TestCrashKeepsWorkInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.enqueue("b1", 0)
		f.checkStarted("a1", "b1")
		f.finish("b1", nil)
		synctest.Wait()

		saved, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		crashed := newFixture(t)
		if err := os.WriteFile(crashed.path, saved, 0o640); err != nil {
			t.Fatal(err)
		}
		crashed.open()
		crashed.run()
		crashed.checkStarted("a1")
	})
}

func TestRunWaitsForWorkWhenStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 0)
		f.enqueue("a2", 0)
		ctx, cancel := context.WithCancel(t.Context())
		cleanedUp := 0
		go func() {
			time.Sleep(time.Minute)
			cancel()
		}()
		f.q.Run(ctx, func(ctx context.Context, _ WorkKey, _ int) error {
			<-ctx.Done()
			time.Sleep(time.Second)
			cleanedUp++
			return ctx.Err()
		})
		if cleanedUp != 1 {
			t.Errorf("work that ended before Run returned = %d, want 1", cleanedUp)
		}
	})
}

func TestEnqueueFailedSaveChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 0)
		f.enqueue("a2", 1)
		// A directory at the temporary path makes the save fail.
		if err := os.Mkdir(f.path+".tmp", 0o750); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"1", "3"} {
			if err := f.q.Enqueue(WorkKey{Agent: "a", Source: "test", Key: key}, 9); err == nil {
				t.Errorf("Enqueue(a%s) succeeded, want an error", key)
			}
		}
		f.run()
		f.checkStarted("a2")
		f.finish("a2", nil)
		f.checkStarted("a1")
		f.finish("a1", nil)
		f.checkStarted()
	})
}

func TestOpenRefusesBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workqueue.json")
	if err := os.WriteFile(path, []byte("{"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Error("Open() of a broken file succeeded, want an error")
	}
}

func (f *fixture) add(names ...string) error {
	var keys []WorkKey
	for _, name := range names {
		keys = append(keys, WorkKey{Agent: name[:1], Source: "test", Key: name[1:]})
	}
	return f.q.Add(keys)
}

func (f *fixture) mustAdd(names ...string) {
	f.t.Helper()
	if err := f.add(names...); err != nil {
		f.t.Fatalf("Add(%q) error = %v", names, err)
	}
}

func TestAddKeepsOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.mustAdd("a3", "a1", "a2", "a3")
		f.run()
		for _, name := range []string{"a3", "a1", "a2"} {
			time.Sleep(time.Millisecond)
			f.checkStarted(name)
			f.finish(name, nil)
		}
		f.checkStarted()
	})
}

func TestAddLeavesQueuedKeysAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.finish("a1", postponeBy(time.Hour))
		f.enqueue("a2", 0)
		f.checkStarted("a1", "a2")
		saved, err := os.Stat(f.path)
		if err != nil {
			t.Fatal(err)
		}

		f.mustAdd("a1", "a2") // one is postponed, the other is being processed
		if now, err := os.Stat(f.path); err != nil || !os.SameFile(saved, now) {
			t.Errorf("Add() of queued keys wrote the file, err = %v", err)
		}
		f.finish("a2", nil)
		time.Sleep(59 * time.Minute)
		f.checkStarted()
		time.Sleep(time.Minute)
		f.checkStarted("a1")
		f.finish("a1", nil)
		synctest.Wait()

		f.mustAdd("a1") // its work is over, so it's new again
		f.checkStarted("a1")
	})
}

func TestAddFailedSaveChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 0)
		// A directory at the temporary path makes the save fail.
		if err := os.Mkdir(f.path+".tmp", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := f.add("a1", "a2"); err == nil {
			t.Error("Add() succeeded, want an error")
		}
		f.run()
		f.checkStarted("a1")
		f.finish("a1", nil)
		f.checkStarted()
	})
}

func TestRunPassesPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 3)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var got []int
		go f.q.Run(ctx, func(_ context.Context, _ WorkKey, priority int) error {
			got = append(got, priority)
			if len(got) == 1 {
				return postponeBy(time.Hour)
			}
			return nil
		})
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if want := []int{3, 3}; !slices.Equal(got, want) {
			t.Errorf("priorities = %v, want %v, also after the key was postponed", got, want)
		}
	})
}

func TestKeysPostponedToTheSameTimeKeepOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		at := time.Now().Add(time.Hour)
		for _, name := range []string{"a2", "a3", "a1"} {
			f.enqueue(name, 0)
			f.checkStarted(name)
			f.finish(name, RequeueAt(at))
		}
		f.stop()
		f.open()
		f.run()
		time.Sleep(time.Hour)
		for _, name := range []string{"a2", "a3", "a1"} {
			f.checkStarted(name)
			f.finish(name, nil)
		}
	})
}

func TestMakeReadyEndsDelays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a2", 0)
		f.finish("a2", postponeBy(time.Hour))
		f.enqueue("a1", 0)
		f.enqueue("b1", 0)
		f.finish("b1", postponeBy(time.Hour))
		f.checkStarted("a2", "a1", "b1")

		f.q.MakeReady()
		f.checkStarted("b1")
		// Its delay is for a reason from before MakeReady.
		f.finish("a1", postponeBy(time.Hour))
		f.checkStarted("a2")
		f.finish("a2", nil)
		f.checkStarted("a1")
		f.finish("a1", postponeBy(time.Hour))
		time.Sleep(time.Hour - time.Second)
		f.checkStarted()
		time.Sleep(time.Second)
		f.checkStarted("a1")
	})
}

func TestHasReadyIgnoresKeyBeingProcessed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.run()
		f.enqueue("a1", 0)
		f.checkStarted("a1")
		f.enqueue("a1", 5)
		if f.q.HasReady("a", 5) {
			t.Error("HasReady() = true for a key that's being processed, want false")
		}
		f.enqueue("a2", 5)
		if !f.q.HasReady("a", 5) {
			t.Error("HasReady() = false with another key ready, want true")
		}
	})
}

func TestHasReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.enqueue("a1", 2)
		f.run()
		f.enqueue("b1", 2)
		check := func(agent string, priority int, want bool) {
			t.Helper()
			synctest.Wait()
			if got := f.q.HasReady(agent, priority); got != want {
				t.Errorf("HasReady(%s, %d) = %v, want %v", agent, priority, got, want)
			}
		}
		check("a", 2, false)
		f.enqueue("a2", 1)
		check("a", 1, true)
		check("a", 2, false)
		check("b", 1, false)

		f.results["a1"] <- RequeueAt(time.Now().Add(time.Hour))
		check("a", 1, false)
		time.Sleep(time.Hour)
		check("a", 2, true)
	})
}

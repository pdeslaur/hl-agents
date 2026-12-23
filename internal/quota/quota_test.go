package quota

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// clockStore opens stores on one file, whose clock is now.
type clockStore struct {
	*Store
	t    *testing.T
	path string
	now  time.Time
}

func newClockStore(t *testing.T) *clockStore {
	c := &clockStore{t: t, path: filepath.Join(t.TempDir(), "quota.json"), now: time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC)}
	c.open()
	return c
}

func (c *clockStore) open() {
	c.t.Helper()
	s, err := openWithClock(c.path, func() time.Time { return c.now })
	if err != nil {
		c.t.Fatalf("openWithClock: %v", err)
	}
	c.Store = s
}

// start starts a run, and checks that it's refused until wait from now, or allowed when wait is zero.
func (c *clockStore) start(windows []Window, wait time.Duration) {
	c.t.Helper()
	var want time.Time
	if wait > 0 {
		want = c.now.Add(wait)
	}
	if got := c.NextSlot("worker", windows); !got.Equal(want) {
		c.t.Errorf("NextSlot at %s = %s, want %s", c.now, got, want)
	}
	if got, err := c.StartRun("worker", windows); err != nil || !got.Equal(want) {
		c.t.Errorf("StartRun at %s = %s, %v, want %s", c.now, got, err, want)
	}
}

func (c *clockStore) checkUsed(windows []Window, want ...int) {
	c.t.Helper()
	if got := c.Used("worker", windows); !slices.Equal(got, want) {
		c.t.Errorf("Used at %s = %v, want %v", c.now, got, want)
	}
}

func TestSlotOpensWhenOldestRunLeavesWindow(t *testing.T) {
	c := newClockStore(t)
	windows := []Window{{Limit: 2, Per: time.Hour}}
	c.start(windows, 0)
	c.now = c.now.Add(10 * time.Minute)
	c.start(windows, 0)
	c.start(windows, 50*time.Minute)

	// The next UTC day doesn't open one.
	c.now = c.now.Add(50*time.Minute - time.Nanosecond)
	c.start(windows, time.Nanosecond)
	c.checkUsed(windows, 2)
	c.now = c.now.Add(time.Nanosecond)
	c.checkUsed(windows, 1)
	c.start(windows, 0)
	c.start(windows, 10*time.Minute)
}

func TestRunWaitsForWindowThatOpensLast(t *testing.T) {
	c := newClockStore(t)
	windows := []Window{{Limit: 1, Per: time.Hour}, {Limit: 2, Per: 3 * time.Hour}}
	c.start(windows, 0)
	c.start(windows, time.Hour)
	c.now = c.now.Add(time.Hour)
	c.start(windows, 0)
	c.checkUsed(windows, 1, 2)
	c.start(windows, 2*time.Hour)
}

func TestLoweredLimitWaitsForEnoughRuns(t *testing.T) {
	c := newClockStore(t)
	for range 3 {
		c.start([]Window{{Limit: 3, Per: 5 * time.Hour}}, 0)
		c.now = c.now.Add(time.Hour)
	}
	// Runs started 3, 2 and 1 hours ago.
	c.start([]Window{{Limit: 2, Per: 5 * time.Hour}}, 3*time.Hour)
	c.start([]Window{{Limit: 1, Per: 5 * time.Hour}}, 4*time.Hour)
}

func TestNoWindowsIsUnlimited(t *testing.T) {
	c := newClockStore(t)
	for range 20 {
		c.start(nil, 0)
	}
	c.checkUsed(nil)
}

func TestRunsAreKeptAfterRestart(t *testing.T) {
	c := newClockStore(t)
	windows := []Window{{Limit: 1, Per: time.Hour}, {Limit: 5, Per: 24 * time.Hour}}
	c.start(windows, 0)
	c.now = c.now.Add(59 * time.Minute)
	c.open()
	c.start(windows, time.Minute)
	// The next UTC day.
	c.now = c.now.Add(time.Minute)
	c.open()
	c.checkUsed(windows, 0, 1)
	c.start(windows, 0)
}

func TestOpenFileWithoutStartTimes(t *testing.T) {
	c := newClockStore(t)
	raw := `{"date": "2026-12-19", "counts": {"worker": 3, "worker o/r issue-1": 2}}`
	if err := os.WriteFile(c.path, []byte(raw), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(c.path, c.now, c.now); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(30 * time.Minute)
	c.open()

	// The runs started when the file was written, at the latest.
	windows := []Window{{Limit: 3, Per: time.Hour}}
	c.checkUsed(windows, 3)
	c.start(windows, 30*time.Minute)
	if got, want := c.Counts(), map[string]int{"worker o/r issue-1": 2}; !maps.Equal(got, want) {
		t.Errorf("attempts = %v, want %v", got, want)
	}

	c.now = c.now.Add(30 * time.Minute)
	c.start(windows, 0)
	c.open()
	c.checkUsed(windows, 1)
}

func TestStoreReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.AddAttempt("worker o/r issue-1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddAttempt("worker o/r issue-2"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset("worker o/r issue-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset("missing"); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	counts := reopened.Counts()
	if counts["worker o/r issue-1"] != 0 || counts["worker o/r issue-2"] != 1 {
		t.Fatalf("counts after Reset = %v", counts)
	}
}

func TestStoreGiveBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Date(2026, 12, 19, 23, 59, 0, 0, time.UTC)
	s, err := openWithClock(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	const key = "worker o/r issue-1"
	day := s.Day()
	for range 2 {
		if err := s.AddAttempt(key); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GiveBack(key, day); err != nil {
		t.Fatal(err)
	}
	reopened, err := openWithClock(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Counts()[key]; got != 1 {
		t.Fatalf("count after GiveBack = %d, want 1", got)
	}

	for range 3 {
		if err := s.GiveBack(key, day); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := s.Counts()[key]; ok {
		t.Fatalf("count after giving back too much = %d, want none", got)
	}

	// An attempt counted yesterday isn't taken off today's count.
	if err := s.AddAttempt(key); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.AddAttempt(key); err != nil {
		t.Fatal(err)
	}
	if err := s.GiveBack(key, day); err != nil {
		t.Fatal(err)
	}
	if got := s.Counts()[key]; got != 1 {
		t.Fatalf("count after giving back yesterday's attempt = %d, want 1", got)
	}
}

func TestStoreModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "quota.json")
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	s, err := openWithClock(path, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun("sweeper", nil); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("quota dir mode = %v, %v, want 0750", fi, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("quota file mode = %v, %v, want 0640", fi, err)
	}
}

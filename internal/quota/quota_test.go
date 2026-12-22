package quota

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreEnforcesCapPersistsAndRollsOver(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "quota.json")
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	s, err := openWithClock(path, clock)
	if err != nil {
		t.Fatalf("openWithClock: %v", err)
	}

	for want := 1; want <= 2; want++ {
		used, ok, err := s.TryConsume("sweeper", 2)
		if err != nil || !ok || used != want {
			t.Fatalf("TryConsume #%d = (%d, %v, %v), want (%d, true, nil)", want, used, ok, err, want)
		}
	}

	used, ok, err := s.TryConsume("sweeper", 2)
	if err != nil || ok || used != 2 {
		t.Fatalf("TryConsume at cap = (%d, %v, %v), want (2, false, nil)", used, ok, err)
	}

	// Reopening on the same day preserves counts.
	reopened, err := openWithClock(path, clock)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.Counts()["sweeper"]; got != 2 {
		t.Fatalf("reopened count = %d, want 2", got)
	}

	// Advancing to the next UTC day resets counts.
	now = now.Add(24 * time.Hour)
	used, ok, err = reopened.TryConsume("sweeper", 2)
	if err != nil || !ok || used != 1 {
		t.Fatalf("TryConsume next day = (%d, %v, %v), want (1, true, nil)", used, ok, err)
	}
}

func TestStoreReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := s.TryConsume("worker o/r issue-1", 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.TryConsume("worker", 0); err != nil {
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
	if counts["worker o/r issue-1"] != 0 || counts["worker"] != 1 {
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
		if _, _, err := s.TryConsume(key, 0); err != nil {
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

	// It never goes below zero.
	for range 3 {
		if err := s.GiveBack(key, day); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := s.Counts()[key]; ok {
		t.Fatalf("count after giving back too much = %d, want none", got)
	}

	// An attempt counted yesterday isn't taken off today's count.
	if _, _, err := s.TryConsume(key, 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, _, err := s.TryConsume(key, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.GiveBack(key, day); err != nil {
		t.Fatal(err)
	}
	if got := s.Counts()[key]; got != 1 {
		t.Fatalf("count after giving back yesterday's attempt = %d, want 1", got)
	}
}

func TestStoreModesAndCurrentFormat(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "quota.json")
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	s, err := openWithClock(path, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TryConsume("sweeper", 5); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("quota dir mode = %v, %v, want 0750", fi, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("quota file mode = %v, %v, want 0640", fi, err)
	}

	// Loading a file written in the current on-disk JSON format works.
	existing := filepath.Join(t.TempDir(), "existing.json")
	raw := "{\n  \"date\": \"2026-12-19\",\n  \"counts\": {\n    \"sweeper\": 3\n  }\n}\n"
	if err := os.WriteFile(existing, []byte(raw), 0o640); err != nil {
		t.Fatal(err)
	}
	loaded, err := openWithClock(existing, clock)
	if err != nil {
		t.Fatalf("openWithClock(existing) = %v", err)
	}
	if got := loaded.Counts()["sweeper"]; got != 3 {
		t.Fatalf("loaded count = %d, want 3", got)
	}
}

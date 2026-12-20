package finish

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, FileName)
	w := &Watch{Dir: dir, Wait: 2 * time.Minute}
	start := time.Unix(1_700_000_000, 0)
	at := func(d time.Duration) time.Time { return start.Add(d) }

	// Working: no marker, never due.
	if w.Due(at(0)) || w.Due(at(time.Hour)) {
		t.Fatal("due without a marker")
	}

	// Finished: due once the marker has stayed for Wait.
	if err := os.WriteFile(marker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.Due(at(time.Hour)) || w.Due(at(time.Hour+time.Minute)) {
		t.Fatal("due before the wait")
	}
	if !w.Due(at(time.Hour + 2*time.Minute)) {
		t.Fatal("not due after the wait")
	}

	// Activity, such as a person in the session, restarts the wait.
	w.Active(at(2 * time.Hour))
	if w.Due(at(2*time.Hour + time.Minute)) {
		t.Fatal("due right after activity")
	}
	if !w.Due(at(2*time.Hour + 2*time.Minute)) {
		t.Fatal("not due after the wait that followed activity")
	}

	// Working again removes the marker.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if w.Due(at(3 * time.Hour)) {
		t.Fatal("due after the marker was removed")
	}

	// Finishing again restarts the wait, even after a long time.
	if err := os.WriteFile(marker, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.Due(at(4 * time.Hour)) {
		t.Fatal("due as soon as the marker came back")
	}
	if !w.Due(at(4*time.Hour + 2*time.Minute)) {
		t.Fatal("not due after the wait")
	}
}

func TestWatchRewrittenMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, FileName)
	w := &Watch{Dir: dir, Wait: time.Minute}
	start := time.Unix(1_700_000_000, 0)
	write := func(data string) {
		t.Helper()
		tmp := filepath.Join(dir, ".tmp")
		if err := os.WriteFile(tmp, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, marker); err != nil {
			t.Fatal(err)
		}
	}
	write("1")
	w.Due(start)
	// The CLI finished another turn between two reads.
	write("22")
	if w.Due(start.Add(time.Minute)) {
		t.Fatal("a rewritten marker didn't restart the wait")
	}
	if !w.Due(start.Add(2 * time.Minute)) {
		t.Fatal("not due after the wait")
	}
}

func TestWatchIgnoresSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	w := &Watch{Dir: dir, Wait: time.Minute}
	start := time.Unix(1_700_000_000, 0)
	if w.Due(start) || w.Due(start.Add(time.Hour)) {
		t.Fatal("a symlink counted as the marker")
	}
}

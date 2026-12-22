package runner

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFinishWatch(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, FinishFileName)
	w := &finishWatch{dir: dir, wait: 2 * time.Minute}
	start := time.Unix(1_700_000_000, 0)
	at := func(d time.Duration) time.Time { return start.Add(d) }

	// Working: no marker, never due.
	if w.due(at(0)) || w.due(at(time.Hour)) {
		t.Fatal("due without a marker")
	}

	// Finished: due once the marker has stayed for wait.
	if err := os.WriteFile(marker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.due(at(time.Hour)) || w.due(at(time.Hour+time.Minute)) {
		t.Fatal("due before the wait")
	}
	if !w.due(at(time.Hour + 2*time.Minute)) {
		t.Fatal("not due after the wait")
	}

	// Working again removes the marker.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if w.due(at(3 * time.Hour)) {
		t.Fatal("due after the marker was removed")
	}

	// Finishing again restarts the wait, even after a long time.
	if err := os.WriteFile(marker, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.due(at(4 * time.Hour)) {
		t.Fatal("due as soon as the marker came back")
	}
	if !w.due(at(4*time.Hour + 2*time.Minute)) {
		t.Fatal("not due after the wait")
	}
}

func TestFinishWatchRewrittenMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, FinishFileName)
	w := &finishWatch{dir: dir, wait: time.Minute}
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
	w.due(start)
	// The CLI finished another turn between two reads.
	write("22")
	if w.due(start.Add(time.Minute)) {
		t.Fatal("a rewritten marker didn't restart the wait")
	}
	if !w.due(start.Add(2 * time.Minute)) {
		t.Fatal("not due after the wait")
	}
}

func TestFinishWatchIgnoresSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, FinishFileName)); err != nil {
		t.Fatal(err)
	}
	w := &finishWatch{dir: dir, wait: time.Minute}
	start := time.Unix(1_700_000_000, 0)
	if w.due(start) || w.due(start.Add(time.Hour)) {
		t.Fatal("a symlink counted as the marker")
	}
}

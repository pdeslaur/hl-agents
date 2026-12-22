package runner

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// FinishGuestDir is where a run's finish folder is mounted in the microVM.
// The agent's CLI creates FinishFileName in this folder when it has nothing
// left to do, and removes it when it starts again.
const FinishGuestDir = "/run/hl-agents/finish"

// FinishFileName is the marker the CLI creates in FinishGuestDir once it's finished.
const FinishFileName = "finished"

// FinishGuestFile is the full path of the finish marker in the microVM.
const FinishGuestFile = FinishGuestDir + "/" + FinishFileName

// DefaultCloseAfter is how long a run stays finished before its session is
// closed, when the agent doesn't set closeAfter.
const DefaultCloseAfter = 2 * time.Minute

// finishWatch tells when the marker in dir has stayed the same for wait. It's
// not safe for concurrent use.
type finishWatch struct {
	dir  string
	wait time.Duration

	seen  finishMarker
	since time.Time
}

// finishMarker is what the host sees of the marker file. Every change to it,
// such as the CLI writing it again, restarts the wait.
type finishMarker struct {
	exists bool
	mod    time.Time
	size   int64
	ino    uint64
}

// due reports whether the run has been finished for wait at now: the marker
// exists, and hasn't changed since.
func (w *finishWatch) due(now time.Time) bool {
	m := readFinishMarker(filepath.Join(w.dir, FinishFileName))
	if m != w.seen || w.since.IsZero() {
		w.seen = m
		w.since = now
	}
	return m.exists && now.Sub(w.since) >= w.wait
}

// readFinishMarker returns what's at p. Anything but a regular file counts as
// no marker, and a symlink isn't followed.
func readFinishMarker(p string) finishMarker {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return finishMarker{}
	}
	m := finishMarker{exists: true, mod: fi.ModTime(), size: fi.Size()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		m.ino = uint64(st.Ino)
	}
	return m
}

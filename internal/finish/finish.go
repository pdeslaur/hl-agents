// Package finish tells when an agent has finished its work, so its session can
// be closed instead of waiting for its time limit.
//
// The agent's CLI creates a marker file in a folder mounted from the host when
// it has nothing left to do, and removes it when it starts again. How it does
// that is up to each CLI, in package harness. The folder belongs to one run,
// and what the guest writes there can only end that run.
package finish

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// GuestDir is where a run's finish folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/finish"

// FileName is the marker the CLI creates in GuestDir once it's finished.
const FileName = "finished"

// GuestFile is the full path of the marker in the microVM.
const GuestFile = GuestDir + "/" + FileName

// DefaultWait is how long a run stays finished before its session is closed,
// when the agent doesn't set closeAfter.
const DefaultWait = 2 * time.Minute

// Watch tells when the marker in Dir has stayed the same for Wait. It's not
// safe for concurrent use.
type Watch struct {
	Dir  string
	Wait time.Duration

	seen  marker
	since time.Time
}

// marker is what the host sees of the marker file. Every change to it, such
// as the CLI writing it again, restarts the wait.
type marker struct {
	exists bool
	mod    time.Time
	size   int64
	ino    uint64
}

// Due reports whether the run has been finished for Wait at now: the marker
// exists, and neither it nor anything passed to Active has changed since.
func (w *Watch) Due(now time.Time) bool {
	m := read(filepath.Join(w.Dir, FileName))
	if m != w.seen || w.since.IsZero() {
		w.seen = m
		w.since = now
	}
	return m.exists && now.Sub(w.since) >= w.Wait
}

// Active records activity at now, such as a person in the session, which
// restarts the wait.
func (w *Watch) Active(now time.Time) {
	w.since = now
}

// read returns what's at path. Anything but a regular file counts as no
// marker, and a symlink isn't followed.
func read(path string) marker {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return marker{}
	}
	m := marker{exists: true, mod: fi.ModTime(), size: fi.Size()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		m.ino = uint64(st.Ino)
	}
	return m
}

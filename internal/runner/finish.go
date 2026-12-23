package runner

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// FinishGuestDir is where a run's FinishDir is mounted in the microVM.
const FinishGuestDir = "/run/hl-agents/finish"

// FinishFileName is the file the agent's CLI creates when it has nothing left to do, and removes when it starts again.
const FinishFileName = "finished"

// FinishGuestFile is the full path of the finish marker in the microVM.
const FinishGuestFile = FinishGuestDir + "/" + FinishFileName

// finishWatch tells when the marker in dir has stayed the same for wait. It isn't safe for concurrent use.
type finishWatch struct {
	dir  string
	wait time.Duration

	seen  finishMarker
	since time.Time
}

// finishMarker changes when the CLI writes the file again, which restarts the wait.
type finishMarker struct {
	exists bool
	mod    time.Time
	size   int64
	ino    uint64
}

func (w *finishWatch) due(now time.Time) bool {
	m := readFinishMarker(filepath.Join(w.dir, FinishFileName))
	if m != w.seen || w.since.IsZero() {
		w.seen = m
		w.since = now
	}
	return m.exists && now.Sub(w.since) >= w.wait
}

// readFinishMarker counts anything but a regular file as no marker, and doesn't follow a symlink.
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

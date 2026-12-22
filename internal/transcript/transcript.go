// Package transcript keeps the session transcripts that agents write during a
// run, in one host folder per run, and deletes them once they're old.
//
// The guest owns everything inside its run folder, so this package treats it
// as untrusted: it never follows a symlink in it, and it only touches it
// through an [os.Root] rooted above it.
package transcript

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// DefaultRetention is how long a run's transcripts are kept by default.
const DefaultRetention = 90 * 24 * time.Hour

// dirMode is the mode of every folder this package creates: only the fleet
// user can read transcripts.
const dirMode = 0o700

// timeLayout is the start time encoded in a run folder's name. Retention reads
// it from there, because the guest can change its folder's modification time.
const timeLayout = "20060102T150405Z"

// Run identifies one run's transcript folder.
type Run struct {
	// ID is unique to the run, so a retry of the same work item gets its own.
	ID string
	// Dir is the run's host folder: <root>/<agent>/<ID>.
	Dir string
}

// Root returns the host folder holding every agent's transcripts.
func Root(stateDir string) string {
	return filepath.Join(stateDir, "transcripts")
}

// NewRun names a run of agent on label that starts at start. It doesn't create
// anything; call [Create] for that.
func NewRun(root, agent, label string, start time.Time) Run {
	id := fmt.Sprintf("%s_%s-%04x", safeName(label), start.UTC().Format(timeLayout), rand.Uint32N(1<<16))
	return Run{ID: id, Dir: filepath.Join(root, safeName(agent), id)}
}

// containerPrefix starts the name of every run's container. The proxy's name
// doesn't start with it.
const containerPrefix = "hl-agents_"

// ContainerName returns a Podman container name for a run of agent.
func ContainerName(agent string, r Run) string {
	return containerPrefix + safeName(agent) + "_" + r.ID
}

// IsContainerName reports whether [ContainerName] could have returned name.
func IsContainerName(name string) bool {
	rest, ok := strings.CutPrefix(name, containerPrefix)
	if !ok {
		return false
	}
	_, id, ok := strings.Cut(rest, "_")
	if !ok {
		return false
	}
	_, ok = startTime(id)
	return ok
}

// ContainerOf reports whether name is the container of a run of agent on label.
func ContainerOf(name, agent, label string) bool {
	// safeName leaves no "_", so one label is never the start of another here.
	return IsContainerName(name) &&
		strings.HasPrefix(name, containerPrefix+safeName(agent)+"_"+safeName(label)+"_")
}

// Create makes r.Dir, and the folders above it up to root, with mode 0700. It
// fails if r.Dir already exists, so two runs never share a folder.
func Create(root string, r Run) error {
	agentDir := filepath.Dir(r.Dir)
	if filepath.Dir(agentDir) != filepath.Clean(root) {
		return fmt.Errorf("transcript folder %s is not under %s", r.Dir, root)
	}
	if err := os.MkdirAll(root, dirMode); err != nil {
		return fmt.Errorf("create transcript root: %w", err)
	}
	for _, dir := range []string{root, agentDir} {
		if err := os.Mkdir(dir, dirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("create transcript folder: %w", err)
		}
		if err := Seal(dir); err != nil {
			return err
		}
	}
	if err := os.Mkdir(r.Dir, dirMode); err != nil {
		return fmt.Errorf("create transcript folder: %w", err)
	}
	return Seal(r.Dir)
}

// Seal sets dir's mode back to 0700, without following a symlink. Call it once
// a run ends, since the guest can change the mode of the folder mounted in it.
func Seal(dir string) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open transcript folder: %w", err)
	}
	defer f.Close()
	if err := f.Chmod(dirMode); err != nil {
		return fmt.Errorf("chmod transcript folder: %w", err)
	}
	return nil
}

// Prune deletes the run folders under root that started more than retention
// before now. It skips folders for which keep returns true, such as those of
// runs still going, and folders whose name it didn't make. It returns the
// folders it deleted.
func Prune(root string, retention time.Duration, now time.Time, keep func(dir string) bool) ([]string, error) {
	agents, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read transcript root: %w", err)
	}
	cutoff := now.Add(-retention)
	var removed []string
	var errs []error
	for _, a := range agents {
		// DirEntry types come from lstat, so a symlink is never a dir here.
		if !a.IsDir() {
			continue
		}
		agentDir := filepath.Join(root, a.Name())
		done, err := pruneAgent(agentDir, cutoff, keep)
		removed = append(removed, done...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return removed, errors.Join(errs...)
}

func pruneAgent(agentDir string, cutoff time.Time, keep func(string) bool) ([]string, error) {
	// os.Root refuses to leave agentDir, whatever symlinks the guest made.
	r, err := os.OpenRoot(agentDir)
	if err != nil {
		return nil, fmt.Errorf("open transcript folder: %w", err)
	}
	defer r.Close()
	runs, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("read transcript folder %s: %w", agentDir, err)
	}
	var removed []string
	var errs []error
	for _, e := range runs {
		started, ok := startTime(e.Name())
		if !e.IsDir() || !ok || !started.Before(cutoff) {
			continue
		}
		dir := filepath.Join(agentDir, e.Name())
		if keep != nil && keep(dir) {
			continue
		}
		if err := removeAll(r, e.Name()); err != nil {
			errs = append(errs, fmt.Errorf("delete transcript folder %s: %w", dir, err))
			continue
		}
		removed = append(removed, dir)
	}
	return removed, errors.Join(errs...)
}

// removeAll deletes name in r. A guest can leave folders it can't be deleted
// from, such as ones with mode 0500, so when the first try fails it makes
// every folder writable and tries again.
func removeAll(r *os.Root, name string) error {
	if err := r.RemoveAll(name); err == nil {
		return nil
	}
	// WalkDir visits a folder before it reads it, so the chmod comes first.
	// Its entries come from lstat, so it never enters a symlink, and os.Root
	// keeps every chmod inside r.
	_ = fs.WalkDir(r.FS(), name, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = r.Chmod(p, dirMode)
		}
		return nil
	})
	return r.RemoveAll(name)
}

// startTime reads the start time from a run folder's name.
func startTime(name string) (time.Time, bool) {
	i := strings.LastIndexByte(name, '_')
	if i < 0 {
		return time.Time{}, false
	}
	stamp, _, ok := strings.Cut(name[i+1:], "-")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(timeLayout, stamp)
	return t, err == nil
}

// safeName makes s usable as one path element and in a container name.
func safeName(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			b[i] = '-'
		}
	}
	out := string(b)
	if out == "" || out[0] == '.' || out[0] == '-' {
		out = "run" + out
	}
	return out
}

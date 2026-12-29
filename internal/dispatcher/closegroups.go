package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

const (
	closeGroupsInterval = 5 * time.Minute
	// closeGroupAfter is how long a session stays open once its last run's tab has closed.
	closeGroupAfter = time.Hour
)

// StartGroupCloser closes idle shared sessions. Call it after RestoreRuns, which finds the runs left.
func (s *Server) StartGroupCloser(ctx context.Context) {
	if s.Config.StateDir == "" || s.OpenGroups == nil || s.CloseGroup == nil {
		return
	}
	s.closerStarted = s.clock()
	go func() {
		ticker := time.NewTicker(closeGroupsInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.closeGroups(ctx)
			}
		}
	}()
}

func (s *Server) closeGroups(ctx context.Context) {
	if s.closeWarned == nil {
		s.closeWarned = map[string]bool{}
	}
	log := clog.FromContext(ctx)
	listCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	keys, err := s.OpenGroups(listCtx)
	if err != nil {
		log.Warn("list shared sessions failed", "err", err)
		return
	}
	for _, key := range keys {
		err := s.closeIfIdle(ctx, key)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !s.closeWarned[key] {
			log.Warn("can't close idle shared session, trying again every "+closeGroupsInterval.String(), "group", key, "err", err)
		}
		s.closeWarned[key] = err != nil
	}
}

// closeIfIdle closes a group's session and deletes its list of runs, if it has been idle for closeGroupAfter.
func (s *Server) closeIfIdle(ctx context.Context, key string) error {
	idle := func() bool { return s.groupIdle(key) }
	if !idle() {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	closed, err := s.CloseGroup(closeCtx, key, idle)
	if err != nil || !closed {
		return err
	}
	clog.FromContext(ctx).Info("closed idle shared session", "group", key)
	return s.forgetGroup(key)
}

// groupIdle reports whether the group has had no open run tab for closeGroupAfter.
func (s *Server) groupIdle(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupInUseLocked(key) {
		return false
	}
	since, ok := s.groupTabClosed[key]
	if !ok {
		since = s.closerStarted
	}
	return s.clock().Sub(since) >= closeGroupAfter
}

// groupInUseLocked reports whether a run of the group is in progress or its tab is still open, or whether that can't be
// told. Call it with s.mu held.
func (s *Server) groupInUseLocked(key string) bool {
	for _, run := range s.savedRuns {
		if run.Group == key {
			return true
		}
	}
	for container := range s.heldRuns {
		// Its saved run can't be read, so it can be of any group.
		if s.savedRuns[container] == nil {
			return true
		}
	}
	return false
}

// forgetGroup deletes a group's list of runs, except those that started while its session closed.
func (s *Server) forgetGroup(key string) error {
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	g, err := s.readGroup(key)
	if err != nil {
		return err
	}
	g.Runs = slices.DeleteFunc(g.Runs, func(r RunRecord) bool { return !s.runs.inProgress(r.ContainerName) })
	if len(g.Runs) > 0 {
		return statefile.WriteJSON(s.groupFile(key), g, 0o700, 0o600)
	}
	if err := os.Remove(s.groupFile(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete runs of group: %w", err)
	}
	return nil
}

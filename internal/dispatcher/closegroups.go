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
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	// closeGroupsInterval is how often sessions of finished work are looked for.
	closeGroupsInterval = 5 * time.Minute
	// closeGroupAfter is how long a session stays open once its work is over.
	closeGroupAfter = time.Hour
	// workEndTimeout bounds asking GitHub about one group as one agent.
	workEndTimeout = 30 * time.Second
)

// StartGroupCloser closes the shared sessions of finished work every
// closeGroupsInterval, until ctx is done. Call it after RestoreRuns, which
// finds the runs still in progress.
func (s *Server) StartGroupCloser(ctx context.Context) {
	if s.Config.StateDir == "" || s.OpenGroups == nil || s.CloseGroup == nil {
		return
	}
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
		err := s.closeIfOver(ctx, key)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !s.closeWarned[key] {
			log.Warn("can't close session of finished work, trying again every "+closeGroupsInterval.String(), "group", key, "err", err)
		}
		s.closeWarned[key] = err != nil
	}
}

// closeIfOver closes the session of the group with this key, and deletes its
// list of runs, if its work has been over for closeGroupAfter.
func (s *Server) closeIfOver(ctx context.Context, key string) error {
	idle := func() bool { return !s.groupInUse(key) }
	if !idle() {
		return nil
	}
	end, err := s.workEnd(ctx, key)
	if err != nil {
		return err
	}
	if end.IsZero() || s.clock().Sub(end) < closeGroupAfter {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	closed, err := s.CloseGroup(closeCtx, key, idle)
	if err != nil || !closed {
		return err
	}
	clog.FromContext(ctx).Info("closed session of finished work", "group", key, "end", end.Format(time.RFC3339))
	return s.forgetGroup(key)
}

// groupInUse reports whether a run of the group is in progress or its tab is
// still open, or whether that can't be told.
func (s *Server) groupInUse(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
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

// workEnd returns when the work of a group ended, zero while it goes on.
func (s *Server) workEnd(ctx context.Context, key string) (time.Time, error) {
	g, err := s.readGroup(key)
	if err != nil {
		return time.Time{}, err
	}
	repo, issue, pullRequest := groupItem(key)
	if issue == 0 && pullRequest == 0 {
		return lastRunEnd(g.Runs), nil
	}
	errs := []error{errors.New("no agent that worked on it can read it on GitHub")}
	tried := map[string]bool{}
	for _, run := range slices.Backward(g.Runs) {
		agent, ok := s.agentConfig(run.Agent)
		if !ok || tried[run.Agent] {
			continue
		}
		tried[run.Agent] = true
		end, err := s.closedAt(ctx, agent, repo, issue, pullRequest)
		if err == nil {
			return end, nil
		}
		errs = append(errs, fmt.Errorf("agent %q: %w", run.Agent, err))
	}
	return time.Time{}, errors.Join(errs...)
}

// lastRunEnd returns when the last of runs ended, zero when there are none. A
// run that a restart interrupted counts from its start.
func lastRunEnd(runs []RunRecord) time.Time {
	var last time.Time
	for _, run := range runs {
		end := run.StartedAt
		if run.FinishedAt != nil {
			end = *run.FinishedAt
		}
		if end.After(last) {
			last = end
		}
	}
	return last
}

// closedAt asks GitHub, as agent, when the issue or else the pull request was
// closed. It's zero while that's open.
func (s *Server) closedAt(ctx context.Context, agent fleet.Agent, repo string, issue, pullRequest int) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, workEndTimeout)
	defer cancel()
	var token string
	if agent.STSIdentity != "" && s.GitHubAuth != nil {
		var err error
		if token, err = s.GitHubAuth.Token(ctx, repo, agent.STSIdentity); err != nil {
			return time.Time{}, fmt.Errorf("mint github token: %w", err)
		}
	}
	client := s.sharedTriggers().client
	if issue > 0 {
		got, err := client.GetIssue(ctx, token, repo, issue)
		return got.ClosedAt, err
	}
	got, err := client.GetPullRequest(ctx, token, repo, pullRequest)
	return got.ClosedAt, err
}

// forgetGroup deletes a group's list of runs, except those that started while
// its session closed.
func (s *Server) forgetGroup(key string) error {
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	g, err := s.readGroup(key)
	if err != nil {
		return err
	}
	g.Runs = slices.DeleteFunc(g.Runs, func(r RunRecord) bool { return !s.inProgress(r.ContainerName) })
	if len(g.Runs) > 0 {
		return statefile.WriteJSON(s.groupFile(key), g, 0o700, 0o600)
	}
	if err := os.Remove(s.groupFile(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete runs of group: %w", err)
	}
	return nil
}

func (s *Server) inProgress(container string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.runs, func(r *RunRecord) bool {
		return r.ContainerName == container && r.Status == "running"
	})
}

package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// maxGroupRuns limits a group's list, except for runs in progress.
const maxGroupRuns = 100

const errInterrupted = "interrupted by a restart of hl-agentd"

// GroupRuns is returned by GET /groups/{key}: the runs that reconcilers started in one repository.
type GroupRuns struct {
	Key string `json:"key"`
	// Runs are oldest first. Over maxGroupRuns, the oldest finished ones are dropped.
	Runs []RunRecord `json:"runs"`
}

func (g *GroupRuns) setRun(rec RunRecord) {
	i := slices.IndexFunc(g.Runs, func(r RunRecord) bool { return r.ContainerName == rec.ContainerName })
	if i < 0 {
		g.Runs = append(g.Runs, rec)
	} else {
		g.Runs[i] = rec
	}
	over := len(g.Runs) - maxGroupRuns
	g.Runs = slices.DeleteFunc(g.Runs, func(r RunRecord) bool {
		if over <= 0 || r.Status == "running" {
			return false
		}
		over--
		return true
	})
}

func (s *Server) groupsRoot() string {
	return filepath.Join(s.Config.StateDir, "groups")
}

func (s *Server) groupFile(key string) string {
	return filepath.Join(s.groupsRoot(), url.PathEscape(key)+".json")
}

// readGroup returns a group without runs when none is saved.
func (s *Server) readGroup(key string) (GroupRuns, error) {
	g := GroupRuns{Key: key, Runs: []RunRecord{}}
	if s.Config.StateDir == "" {
		return g, nil
	}
	raw, err := os.ReadFile(s.groupFile(key))
	if errors.Is(err, fs.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return GroupRuns{}, fmt.Errorf("read runs of group: %w", err)
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return GroupRuns{}, fmt.Errorf("parse runs of group %s: %w", s.groupFile(key), err)
	}
	return g, nil
}

// updateGroup saves what change does to a group's list. It only logs a failure, since the list never stops a run.
func (s *Server) updateGroup(ctx context.Context, key string, change func(*GroupRuns)) {
	if s.Config.StateDir == "" {
		return
	}
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	g, err := s.readGroup(key)
	if err == nil {
		change(&g)
		err = statefile.WriteJSON(s.groupFile(key), g, 0o700, 0o600)
	}
	if err != nil {
		clog.FromContext(ctx).Warn("save runs of group failed", "group", key, "err", err)
	}
}

func groupKey(g *runner.Group) string {
	if g == nil {
		return ""
	}
	return g.Key
}

func (s *Server) saveGroupRun(ctx context.Context, p *preparedRun) {
	if p.group == nil {
		return
	}
	rec := s.runs.copyOf(p.record)
	s.updateGroup(ctx, p.group.Key, func(g *GroupRuns) { g.setRun(rec) })
}

// interruptGroupRun records that a restart interrupted run, unless its result is known.
func (s *Server) interruptGroupRun(ctx context.Context, run *savedRun) {
	if run.Group == "" {
		return
	}
	s.interruptRuns(ctx, run.Group, func(container string) bool { return container != run.ContainerName })
}

// interruptGroupRuns records that a restart interrupted every run without a result, except the containers in going.
func (s *Server) interruptGroupRuns(ctx context.Context, going map[string]bool) {
	entries, err := os.ReadDir(s.groupsRoot())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			clog.FromContext(ctx).Warn("read runs of groups failed", "err", err)
		}
		return
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		key, err := url.PathUnescape(name)
		if err != nil {
			continue
		}
		s.interruptRuns(ctx, key, func(container string) bool { return going[container] })
	}
}

func (s *Server) interruptRuns(ctx context.Context, key string, going func(container string) bool) {
	interrupted := func(r RunRecord) bool { return r.Status == "running" && !going(r.ContainerName) }
	g, err := s.readGroup(key)
	if err != nil {
		clog.FromContext(ctx).Warn("read runs of group failed", "group", key, "err", err)
		return
	}
	if !slices.ContainsFunc(g.Runs, interrupted) {
		return
	}
	s.updateGroup(ctx, key, func(g *GroupRuns) {
		for i, r := range g.Runs {
			if interrupted(r) {
				// When it ended is unknown, so it has no FinishedAt.
				g.Runs[i].Status, g.Runs[i].Error = "failed", errInterrupted
			}
		}
	})
}

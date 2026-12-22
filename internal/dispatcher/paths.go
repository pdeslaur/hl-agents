package dispatcher

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
)

// PathsFile returns the state file keeping agent's last completed path audits.
func PathsFile(stateDir, agent string) string {
	return filepath.Join(stateDir, "paths", agent+".json")
}

// pathStore returns agent's Store, opening it lazily under StateDir, or
// (nil, nil) when the fleet has no StateDir.
func (s *Server) pathStore(agent string) (*githubpaths.Store, error) {
	if s.Config.StateDir == "" {
		return nil, nil
	}
	if agent == "" || agent == "." || agent == ".." || strings.ContainsAny(agent, "/\\") {
		return nil, fmt.Errorf("invalid agent name %q for path state", agent)
	}
	s.mu.Lock()
	if st, ok := s.pathStores[agent]; ok {
		s.mu.Unlock()
		return st, nil
	}
	s.mu.Unlock()

	st, err := githubpaths.OpenStore(PathsFile(s.Config.StateDir, agent))
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pathStores == nil {
		s.pathStores = map[string]*githubpaths.Store{}
	}
	if existing, ok := s.pathStores[agent]; ok {
		return existing, nil
	}
	s.pathStores[agent] = st
	return st, nil
}

// recordPathAudit persists the audited path's tree SHA and commit after a successful run.
func (s *Server) recordPathAudit(ctx context.Context, p *preparedRun) {
	if p.pathWork == nil {
		return
	}
	log := clog.FromContext(ctx)
	st, err := s.pathStore(p.record.Agent)
	if err != nil {
		log.Warn("open path audit state failed", "agent", p.record.Agent, "repo", p.repo, "path", p.pathWork.Path, "err", err)
		return
	}
	if st == nil {
		return
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	if err := st.Record(p.repo, p.pathWork.Path, p.pathWork.TreeSHA, p.pathWork.Commit, now().UTC()); err != nil {
		log.Warn("record path audit failed", "agent", p.record.Agent, "repo", p.repo, "path", p.pathWork.Path, "err", err)
	}
}

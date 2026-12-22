package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// pullRequestTimeout bounds looking up the pull request of a run that ended.
const pullRequestTimeout = 30 * time.Second

// errInterrupted is the error of a run that a restart interrupted.
const errInterrupted = "interrupted by a restart of hl-agentd"

// GroupRuns is returned by GET /groups/{key}: the runs that triggers started
// for one issue and its pull request, or for another group that shares a
// session. Title is untrusted text.
type GroupRuns struct {
	Key   string `json:"key"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url,omitempty"`
	// PullRequest is zero while none is known.
	PullRequest int `json:"pullRequest,omitempty"`
	// Runs are oldest first.
	Runs []RunRecord `json:"runs"`
}

// setRun adds rec, or replaces the record of the same run.
func (g *GroupRuns) setRun(rec RunRecord) {
	i := slices.IndexFunc(g.Runs, func(r RunRecord) bool { return r.ContainerName == rec.ContainerName })
	if i < 0 {
		g.Runs = append(g.Runs, rec)
		return
	}
	g.Runs[i] = rec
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

// updateGroup saves what change does to a group's list. It only logs a failure,
// since the list never stops a run.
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

// saveGroupRun saves p's record as it is now in the list of its group, if it
// has one.
func (s *Server) saveGroupRun(ctx context.Context, p *preparedRun) {
	if p.group == nil {
		return
	}
	s.mu.Lock()
	rec := *p.record
	s.mu.Unlock()
	s.updateGroup(ctx, p.group.Key, func(g *GroupRuns) { g.setRun(rec) })
}

// startGroupRun is saveGroupRun for a new run, and also saves what its work
// item tells about the group.
func (s *Server) startGroupRun(ctx context.Context, p *preparedRun, itemURL string, pullRequest int) {
	if p.group == nil {
		return
	}
	s.updateGroup(ctx, p.group.Key, func(g *GroupRuns) {
		if g.Title == "" || !p.group.TitleIsFallback {
			g.Title, g.URL = p.group.Title, itemURL
		}
		if pullRequest > 0 {
			g.PullRequest = pullRequest
		}
		g.setRun(*p.record)
	})
}

// findPullRequest saves the pull request of the issue that p worked on, which
// p may have opened.
func (s *Server) findPullRequest(ctx context.Context, p *preparedRun) {
	if s.Config.StateDir == "" || p.group == nil || p.issue <= 0 || p.agent.STSIdentity == "" || s.GitHubAuth == nil {
		return
	}
	// The run's context can be done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pullRequestTimeout)
	defer cancel()
	log := clog.FromContext(ctx)
	// The run's own token may have expired, and isn't known after a restart.
	token, err := s.GitHubAuth.Token(ctx, p.repo, p.agent.STSIdentity)
	if err != nil {
		log.Warn("find pull request of run failed", "agent", p.record.Agent, "label", p.label, "err", err)
		return
	}
	prs, err := s.sharedTriggers().client.ListPullRequests(ctx, token, p.repo,
		github.PullRequestQuery{State: "all", Branch: githubissues.BranchName(p.issue)})
	if err != nil {
		log.Warn("find pull request of run failed", "agent", p.record.Agent, "label", p.label, "err", err)
		return
	}
	if len(prs) == 0 {
		return
	}
	s.updateGroup(ctx, p.group.Key, func(g *GroupRuns) { g.PullRequest = prs[0].Number })
}

// interruptGroupRun records in the list of run's group that a restart
// interrupted it, unless its result is known.
func (s *Server) interruptGroupRun(ctx context.Context, run *savedRun) {
	if run.Group == "" {
		return
	}
	s.interruptRuns(ctx, run.Group, func(container string) bool { return container != run.ContainerName })
}

// interruptGroupRuns records that a restart interrupted every run in the lists
// that has no result, except those in going, by container name.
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

func (s *Server) handleGroupRuns(w http.ResponseWriter, r *http.Request) {
	g, err := s.readGroup(r.PathValue("key"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(g)
}

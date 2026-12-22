package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// interactiveRetention is how long an interactive session that isn't running
// can be resumed after it was last used. Its clone is deleted then.
const interactiveRetention = 7 * 24 * time.Hour

// interactiveSession is what it takes to resume an interactive run: its clone,
// found by agent and label, and its transcripts.
type interactiveSession struct {
	Agent string `json:"agent"`
	Label string `json:"label"`
	Repo  string `json:"repo"`
	// CLI is the program the conversation is with, which no other can read.
	// It's empty for a session saved before hl-agentd saved it.
	CLI string `json:"cli,omitempty"`
	// TranscriptDir is the host folder with the session's conversation.
	TranscriptDir string `json:"transcriptDir"`
	// SessionID and BlockID are the Rex session of its last run, which can
	// outlive hl-agentd.
	SessionID string `json:"sessionId,omitempty"`
	BlockID   string `json:"blockId,omitempty"`
	// UsedAt is when its last run started or ended.
	UsedAt time.Time `json:"usedAt"`
}

// interactiveName matches the agent names and labels that can name a file.
var interactiveName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *Server) interactiveRoot() string {
	return filepath.Join(s.Config.StateDir, "interactive")
}

func (s *Server) interactiveFile(agent, label string) string {
	return filepath.Join(s.interactiveRoot(), agent, label+".json")
}

// loadInteractive returns the saved session of agent on label, or nil when
// there's none.
func (s *Server) loadInteractive(agent, label string) (*interactiveSession, error) {
	if s.Config.StateDir == "" || !interactiveName.MatchString(agent) || !interactiveName.MatchString(label) {
		return nil, nil
	}
	return readInteractive(s.interactiveFile(agent, label))
}

func readInteractive(file string) (*interactiveSession, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read interactive session: %w", err)
	}
	var is interactiveSession
	if err := json.Unmarshal(raw, &is); err != nil {
		return nil, fmt.Errorf("parse interactive session %s: %w", file, err)
	}
	return &is, nil
}

// saveInteractive saves is as used now.
func (s *Server) saveInteractive(is *interactiveSession) error {
	is.UsedAt = s.clock().UTC()
	if err := statefile.WriteJSON(s.interactiveFile(is.Agent, is.Label), is, 0o700, 0o600); err != nil {
		return fmt.Errorf("save interactive session: %w", err)
	}
	return nil
}

// listInteractive returns the saved sessions, the last used first. It skips
// those it can't read.
func (s *Server) listInteractive(ctx context.Context) []*interactiveSession {
	if s.Config.StateDir == "" {
		return nil
	}
	out, err := s.readInteractives()
	if err != nil {
		clog.FromContext(ctx).Warn("skipping interactive sessions", "err", err)
	}
	slices.SortFunc(out, func(a, b *interactiveSession) int { return b.UsedAt.Compare(a.UsedAt) })
	return out
}

// readInteractives returns the saved sessions it can read, and an error for
// those it can't.
func (s *Server) readInteractives() ([]*interactiveSession, error) {
	files, err := filepath.Glob(filepath.Join(s.interactiveRoot(), "*", "*.json"))
	if err != nil {
		return nil, err
	}
	var out []*interactiveSession
	var errs []error
	for _, f := range files {
		is, err := readInteractive(f)
		if err != nil {
			errs = append(errs, err)
		} else if is != nil {
			out = append(out, is)
		}
	}
	return out, errors.Join(errs...)
}

// InteractiveRequest is the JSON payload for POST /interactive.
type InteractiveRequest struct {
	Agent string `json:"agent"`
	Repo  string `json:"repo,omitempty"`
	Label string `json:"label,omitempty"`
	// Resume is the label of the session to take up again. It keeps its repo
	// and label.
	Resume string `json:"resume,omitempty"`
}

// handleInteractive has an endpoint of its own, so that an hl-agentd without
// interactive runs refuses the request instead of starting another kind of run.
func (s *Server) handleInteractive(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req InteractiveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rec, err := s.DispatchInteractive(baseCtx, req)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

// DispatchInteractive starts an interactive run, or takes up the one that
// req.Resume names, and returns once its Rex session is open. The run goes on
// until the person exits the agent or it reaches its ttl.
func (s *Server) DispatchInteractive(ctx context.Context, req InteractiveRequest) (RunRecord, error) {
	if s.Config.StateDir == "" || s.Worktrees == nil {
		return RunRecord{}, fmt.Errorf("%w: interactive runs need a state directory and worktrees", errInvalidRequest)
	}
	agent, ok := s.agentConfig(req.Agent)
	if !ok {
		return RunRecord{}, fmt.Errorf("%w %q", errUnknownAgent, req.Agent)
	}

	is := &interactiveSession{Agent: req.Agent}
	if req.Resume != "" {
		if req.Repo != "" || req.Label != "" {
			return RunRecord{}, fmt.Errorf("%w: resume keeps the session's repo and label, so it can't set them", errInvalidRequest)
		}
		saved, err := s.loadInteractive(req.Agent, req.Resume)
		if err != nil {
			return RunRecord{}, err
		}
		if saved == nil {
			return RunRecord{}, fmt.Errorf("%w: agent %q has no session %q to resume%s", errInvalidRequest, req.Agent, req.Resume, s.resumable(ctx, req.Agent))
		}
		open, err := s.openInteractive(ctx, saved)
		if err != nil {
			return RunRecord{}, err
		}
		if open != nil {
			return *open, nil
		}
		is = saved
	} else {
		repo, err := interactiveRepo(req.Agent, agent, req.Repo)
		if err != nil {
			return RunRecord{}, fmt.Errorf("%w: %w", errInvalidRequest, err)
		}
		if req.Label == "" {
			req.Label = fmt.Sprintf("%s-%d", req.Agent, s.clock().Unix())
		}
		if !interactiveName.MatchString(req.Label) || !interactiveName.MatchString(req.Agent) {
			return RunRecord{}, fmt.Errorf("%w: label %q can only have letters, digits, \".\", \"_\" and \"-\"", errInvalidRequest, req.Label)
		}
		is.Repo, is.Label = repo, req.Label
	}

	p, err := s.prepare(ctx, DispatchRequest{Agent: is.Agent, Repo: is.Repo, Label: is.Label, interactive: is})
	if err != nil {
		return RunRecord{}, err
	}
	opened, ended := make(chan struct{}), make(chan struct{})
	p.opened = opened
	go func() {
		defer close(ended)
		s.execute(ctx, p)
	}()
	select {
	case <-opened:
	case <-ended:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return *p.record, nil
}

// checkInteractive reports why a person can't work with c, a CLI of agent
// name, in a terminal.
func checkInteractive(name string, c fleet.CLI) error {
	if c.CLI != "" && c.CLI != harness.Claude {
		return fmt.Errorf("agent %q runs %s, and only %s can be interactive", name, c.CLI, harness.Claude)
	}
	if slices.Contains(c.Command, "-p") || slices.Contains(c.Command, "--print") {
		return fmt.Errorf("agent %q isn't interactive: its command runs one prompt and exits", name)
	}
	return nil
}

// interactiveRepo returns the repository of agent that repo names, in full or
// without its owner. An empty repo names the agent's only one.
func interactiveRepo(name string, agent fleet.Agent, repo string) (string, error) {
	var matches []string
	for _, r := range agent.Repos {
		_, short, _ := strings.Cut(r, "/")
		if repo == "" || repo == r || repo == short {
			matches = append(matches, r)
		}
	}
	switch {
	case len(matches) == 1:
		return matches[0], nil
	case len(matches) > 1:
		return "", fmt.Errorf("choose a repo: %s", strings.Join(matches, ", "))
	case len(agent.Repos) == 0:
		return "", fmt.Errorf("agent %q has no repos", name)
	default:
		return "", fmt.Errorf("repo %q not allowed for agent %q, which has %s", repo, name, strings.Join(agent.Repos, ", "))
	}
}

// resumable lists the labels agent can resume, for an error message.
func (s *Server) resumable(ctx context.Context, agent string) string {
	var labels []string
	for _, is := range s.listInteractive(ctx) {
		if is.Agent == agent {
			labels = append(labels, is.Label)
		}
	}
	if len(labels) == 0 {
		return ""
	}
	return ": it has " + strings.Join(labels, ", ")
}

// openInteractive returns the record of is's run when its Rex session is still
// open, and nil when it isn't. The run can be one that an earlier hl-agentd
// started.
func (s *Server) openInteractive(ctx context.Context, is *interactiveSession) (*RunRecord, error) {
	if is.SessionID == "" || s.SessionOpen == nil {
		return nil, nil
	}
	open, err := s.SessionOpen(ctx, is.SessionID)
	if err != nil {
		return nil, fmt.Errorf("check whether session %q is still open: %w", is.Label, err)
	}
	if !open {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.SessionID == is.SessionID {
			rec := *r
			return &rec, nil
		}
	}
	return &RunRecord{
		Label:         is.Label,
		Agent:         is.Agent,
		Repo:          is.Repo,
		CLI:           is.CLI,
		Status:        "running",
		SessionID:     is.SessionID,
		BlockID:       is.BlockID,
		StartedAt:     is.UsedAt,
		TranscriptDir: is.TranscriptDir,
	}, nil
}

// openClone gives p's interactive session its clone: the one it left when it
// resumes, a fresh one otherwise. Call done once the run is over, with whether
// the agent started. It keeps the clone, unless a new session never started.
func (s *Server) openClone(ctx context.Context, p *preparedRun, ghToken string) (dir string, done func(started bool), _ error) {
	is := p.interactive
	log := clog.FromContext(ctx)
	if p.resumes {
		dir, err := s.Worktrees.Reuse(is.Agent, is.Label)
		if err != nil {
			return "", nil, err
		}
		return dir, func(bool) {
			defer s.Worktrees.Release(dir)
			if err := s.saveInteractive(is); err != nil {
				log.Warn("save interactive session failed", "label", is.Label, "err", err)
			}
		}, nil
	}

	dir, remove, err := s.Worktrees.Prepare(ctx, p.repo, is.Agent, is.Label, ghToken)
	if err != nil {
		return "", nil, err
	}
	discard := func() {
		if err := errors.Join(remove(), os.RemoveAll(s.interactiveFile(is.Agent, is.Label))); err != nil {
			log.Warn("cleanup worktree failed", "label", is.Label, "err", err)
		}
	}
	// Saved before the agent starts, so its work is never in a clone that
	// can't be resumed.
	if err := s.saveInteractive(is); err != nil {
		discard()
		return "", nil, err
	}
	return dir, func(started bool) {
		if !started {
			discard()
			return
		}
		defer s.Worktrees.Release(dir)
		if err := s.saveInteractive(is); err != nil {
			log.Warn("save interactive session failed", "label", is.Label, "err", err)
		}
	}, nil
}

// tabOpened records the Rex tab of p's run once it's open.
func (s *Server) tabOpened(ctx context.Context, p *preparedRun, tab runner.Tab) {
	if p.saved != nil {
		p.saved.SessionID, p.saved.WindowID = tab.SessionID, tab.WindowID
		p.saved.Wait.BlockID, p.saved.Wait.OpenedAt = tab.BlockID, time.Now().UTC()
		p.saved.EndsAt = p.saved.Wait.OpenedAt.Add(p.saved.Wait.TTL)
		if err := s.saveRun(p.saved); err != nil {
			clog.FromContext(ctx).Error("save run failed, a restart won't close its tab", "label", p.label, "session", tab.SessionID, "err", err)
		}
	}
	if p.interactive != nil {
		p.interactive.SessionID, p.interactive.BlockID = tab.SessionID, tab.BlockID
		if err := s.saveInteractive(p.interactive); err != nil {
			clog.FromContext(ctx).Warn("save interactive session failed", "label", p.label, "err", err)
		}
	}
	// Only now, so a restart finds any session that the record names.
	s.mu.Lock()
	p.record.SessionID = tab.SessionID
	p.record.WindowID = tab.WindowID
	p.record.BlockID = tab.BlockID
	s.mu.Unlock()
	s.saveGroupRun(ctx, p)
	if p.opened != nil {
		close(p.opened)
	}
}

// hasConversation reports whether Claude Code saved a conversation in dir, its
// projects folder. The guest owns dir, so it's only read through an [os.Root].
func hasConversation(dir string) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	files, err := fs.Glob(r.FS(), "*/*.jsonl")
	return err == nil && len(files) > 0
}

// PruneInteractive deletes the clones of interactive sessions that were last
// used longer ago than interactiveRetention, and forgets the sessions. Those
// still running are kept. Their transcripts have a retention of their own.
func (s *Server) PruneInteractive(ctx context.Context) {
	if s.Worktrees == nil {
		return
	}
	log := clog.FromContext(ctx)
	cutoff := s.clock().Add(-interactiveRetention)
	for _, is := range s.listInteractive(ctx) {
		if !is.UsedAt.Before(cutoff) {
			continue
		}
		open, err := s.openInteractive(ctx, is)
		if err != nil {
			log.Warn("keeping interactive session", "agent", is.Agent, "label", is.Label, "err", err)
			continue
		}
		if open != nil {
			continue
		}
		// It fails for a session that a run is using.
		if err := s.Worktrees.Remove(is.Agent, is.Label); err != nil {
			log.Warn("delete interactive clone failed", "agent", is.Agent, "label", is.Label, "err", err)
			continue
		}
		if err := os.Remove(s.interactiveFile(is.Agent, is.Label)); err != nil {
			log.Warn("forget interactive session failed", "agent", is.Agent, "label", is.Label, "err", err)
			continue
		}
		log.Info("deleted unused interactive session", "agent", is.Agent, "label", is.Label, "usedAt", is.UsedAt.Format(time.RFC3339))
	}
}

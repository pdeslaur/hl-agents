package dispatcher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// interactiveRetention is how long after its last use a session can be resumed. Its clone is deleted then.
const interactiveRetention = 7 * 24 * time.Hour

// interactiveSession is what it takes to resume an interactive run. Its clone is found by agent and label.
type interactiveSession struct {
	Agent string `json:"agent"`
	Label string `json:"label"`
	Repo  string `json:"repo"`
	// CLI is the only program that can read the conversation, empty for a session saved before hl-agentd saved it.
	CLI           string `json:"cli,omitempty"`
	TranscriptDir string `json:"transcriptDir"`
	// ConversationDir is what the CLI resumes from, empty when that's TranscriptDir.
	ConversationDir string `json:"conversationDir,omitempty"`
	// SessionID and BlockID are the Rex session of its last run, which can outlive hl-agentd.
	SessionID string `json:"sessionId,omitempty"`
	BlockID   string `json:"blockId,omitempty"`
	// UsedAt is when its last run started or ended.
	UsedAt time.Time `json:"usedAt"`
}

func (is *interactiveSession) conversationDir() string {
	return cmp.Or(is.ConversationDir, is.TranscriptDir)
}

// interactiveName matches the agent names and labels that can name a file.
var interactiveName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *Server) interactiveRoot() string {
	return filepath.Join(s.Config.StateDir, "interactive")
}

func (s *Server) interactiveFile(agent, label string) string {
	return filepath.Join(s.interactiveRoot(), agent, label+".json")
}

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

// listInteractive returns the saved sessions it can read, the last used first.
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

// readInteractives returns the saved sessions it can read, and an error for those it can't.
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
	// Resume is the label of the session to take up again. It keeps its repo and label.
	Resume string `json:"resume,omitempty"`
}

// DispatchInteractive starts an interactive run, or takes up the one that req.Resume names, and returns once its Rex
// session is open. The run goes on until the person exits the agent or it reaches its ttl.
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
	return s.runs.copyOf(p.record), nil
}

// checkInteractive reports why a person can't work with c in a terminal.
func checkInteractive(name string, c fleet.CLI) error {
	for _, arg := range c.Command {
		flag, _, _ := strings.Cut(arg, "=")
		if slices.Contains([]string{"-p", "--print", "--prompt"}, flag) {
			return fmt.Errorf("agent %q isn't interactive: its command has %s, so it runs one prompt and exits", name, flag)
		}
	}
	return nil
}

// interactiveRepo finds the agent's repository named repo, with or without its owner. An empty repo names the only one.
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

// openInteractive returns the record of is's run, which an earlier hl-agentd may have started, or nil when it's closed.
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
	if rec, ok := s.runs.bySession(is.SessionID); ok {
		return &rec, nil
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

// openClone gives p's interactive session its clone: the one it left when it resumes, a fresh one otherwise. Call done
// once the run is over, with whether the agent started. It keeps the clone, unless a new session never started.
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
	// Saved before the agent starts, so its work is never in a clone that can't be resumed.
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
	s.runs.update(p.record, func(rec *RunRecord) {
		rec.SessionID = tab.SessionID
		rec.WindowID = tab.WindowID
		rec.BlockID = tab.BlockID
	})
	s.saveGroupRun(ctx, p)
	if p.opened != nil {
		close(p.opened)
	}
}

// hasConversation reports whether dir has a conversation, which pattern matches. The guest owns dir, so it's only read
// through an [os.Root].
func hasConversation(dir, pattern string) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	files, err := fs.Glob(r.FS(), pattern)
	return err == nil && len(files) > 0
}

// PruneInteractive deletes the sessions, and their clones, that nobody used for interactiveRetention, except those
// still running. PruneTranscripts deletes their transcripts and conversations.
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

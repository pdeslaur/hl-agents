package dispatcher

import (
	"context"
	"path"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
)

// openTranscripts creates p's transcript folder and returns its mount, or nil when p has none. Call done once the run
// is over: it sets the folder's mode back to 0700 and lets PruneTranscripts delete it.
func (s *Server) openTranscripts(ctx context.Context, p *preparedRun) (_ *runner.Mount, done func(), _ error) {
	if p.transcripts == nil {
		return nil, func() {}, nil
	}
	dir := p.transcripts.Dir
	s.holdTranscripts(dir)

	// A resumed session goes on in the folder it already has.
	if !p.resumes {
		if err := transcript.Create(transcript.Root(s.Config.StateDir), *p.transcripts); err != nil {
			s.releaseTranscripts(dir)
			return nil, nil, err
		}
	}
	guestPath := p.cliConfig.TranscriptPath
	if guestPath == "" {
		guestPath = p.cli.TranscriptPath()
	}
	return &runner.Mount{
		Name:      "transcript folder",
		HostPath:  dir,
		GuestPath: guestPath,
		Relabel:   runner.RelabelPrivate,
	}, func() { s.closeTranscripts(ctx, p.label, dir) }, nil
}

// openConversations returns the mount of the folder that p's CLI resumes from, or nil when transcripts, the mount of p's
// transcript folder, is enough. Call done as for openTranscripts.
func (s *Server) openConversations(ctx context.Context, p *preparedRun, transcripts *runner.Mount) (_ *runner.Mount, done func(), _ error) {
	done = func() {}
	is := p.interactive
	if is == nil {
		return nil, done, nil
	}
	guestPath, _ := p.cli.Conversations()
	if guestPath == p.cli.TranscriptPath() {
		return nil, done, nil
	}
	// The agent's transcriptPath can be that folder, and Podman refuses two mounts at the same path.
	samePath := path.Clean(transcripts.GuestPath) == guestPath

	if !p.resumes && !samePath {
		root := transcript.ConversationsRoot(s.Config.StateDir)
		run := transcript.NewRun(root, is.Agent, is.Label, p.record.StartedAt)
		s.holdTranscripts(run.Dir)
		if err := transcript.Create(root, run); err != nil {
			s.releaseTranscripts(run.Dir)
			return nil, nil, err
		}
		is.ConversationDir = run.Dir
	}
	if dir := is.ConversationDir; dir != "" {
		s.holdTranscripts(dir)
		done = func() { s.closeTranscripts(ctx, p.label, dir) }
	}
	if samePath {
		// The transcriptPath can have changed since the session started, and the conversation matters more.
		transcripts.HostPath = is.conversationDir()
		return nil, done, nil
	}
	return &runner.Mount{
		Name:      "conversations folder",
		HostPath:  is.conversationDir(),
		GuestPath: guestPath,
		Relabel:   runner.RelabelPrivate,
	}, done, nil
}

// holdTranscripts keeps PruneTranscripts from deleting dir.
func (s *Server) holdTranscripts(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeTranscripts == nil {
		s.activeTranscripts = map[string]bool{}
	}
	s.activeTranscripts[dir] = true
}

func (s *Server) releaseTranscripts(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.activeTranscripts, dir)
}

func (s *Server) closeTranscripts(ctx context.Context, label, dir string) {
	defer s.releaseTranscripts(dir)
	// The guest can change its folder's mode; this doesn't log its contents.
	if err := transcript.Seal(dir); err != nil {
		clog.FromContext(ctx).Warn("seal transcript folder failed", "label", label, "err", err)
	}
}

const transcriptPruneInterval = time.Hour

// StartTranscriptPruner deletes old transcripts, unused interactive sessions and their conversations now and then every hour.
func (s *Server) StartTranscriptPruner(ctx context.Context) {
	if s.Config.StateDir == "" {
		return
	}
	go func() {
		ticker := time.NewTicker(transcriptPruneInterval)
		defer ticker.Stop()
		for {
			s.PruneInteractive(ctx)
			s.PruneTranscripts(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// PruneTranscripts deletes the transcripts of runs that started longer ago than the fleet's retention, and conversations
// after interactiveRetention, except those of runs still going and of interactive sessions that can be resumed.
func (s *Server) PruneTranscripts(ctx context.Context, now time.Time) {
	log := clog.FromContext(ctx)
	retention := transcript.DefaultRetention
	if days := s.Config.TranscriptRetentionDays; days > 0 {
		retention = time.Duration(days) * 24 * time.Hour
	}
	resumable := map[string]bool{}
	for _, is := range s.listInteractive(ctx) {
		resumable[is.TranscriptDir] = true
		resumable[is.ConversationDir] = true
	}
	keep := func(dir string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.activeTranscripts[dir] || resumable[dir]
	}
	removed, err := transcript.Prune(transcript.Root(s.Config.StateDir), retention, now, keep)
	if len(removed) > 0 {
		log.Info("deleted old transcripts", "runs", len(removed), "retention", retention.String())
	}
	if err != nil {
		log.Warn("delete old transcripts failed", "err", err)
	}

	removed, err = transcript.Prune(transcript.ConversationsRoot(s.Config.StateDir), interactiveRetention, now, keep)
	if len(removed) > 0 {
		log.Info("deleted conversations of unused interactive sessions", "sessions", len(removed))
	}
	if err != nil {
		log.Warn("delete conversations failed", "err", err)
	}
}

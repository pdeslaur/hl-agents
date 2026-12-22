package dispatcher

import (
	"context"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
)

// openTranscripts creates p's transcript folder and returns its mount, or nil
// when p has none. Call done once the run is over: it sets the folder's mode
// back to 0700 and lets PruneTranscripts delete it.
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

// transcriptPruneInterval is how often old transcripts are looked for.
const transcriptPruneInterval = time.Hour

// StartTranscriptPruner deletes old transcripts and unused interactive sessions
// now and then every hour, until ctx is done.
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

// PruneTranscripts deletes the transcripts of runs that started longer ago
// than the fleet's retention, except those of runs still going and of
// interactive sessions that can be resumed.
func (s *Server) PruneTranscripts(ctx context.Context, now time.Time) {
	log := clog.FromContext(ctx)
	retention := transcript.DefaultRetention
	if days := s.Config.TranscriptRetentionDays; days > 0 {
		retention = time.Duration(days) * 24 * time.Hour
	}
	resumable := map[string]bool{}
	for _, is := range s.listInteractive(ctx) {
		resumable[is.TranscriptDir] = true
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
}

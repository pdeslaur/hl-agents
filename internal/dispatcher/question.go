package dispatcher

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// defaultQuestionPoll is how often a run's question file is read while the
// run is going.
const defaultQuestionPoll = 10 * time.Second

// questionTimeout bounds the GitHub calls that post a question once its run
// is over, which can be after the run's context is done.
const questionTimeout = time.Minute

// questionsRoot returns the folder holding the open questions and each
// run's question folder.
func questionsRoot(stateDir string) string {
	return filepath.Join(stateDir, "questions")
}

// QuestionsFile returns the file that keeps the open questions.
func QuestionsFile(stateDir string) string {
	return filepath.Join(questionsRoot(stateDir), "questions.json")
}

// questionRun watches one run's question folder.
type questionRun struct {
	s          *Server
	agentName  string
	agent      fleet.Agent
	repo       string
	issue      int
	dir        string
	guestToken string

	// asked is closed once the run's question is posted, so its session can
	// close: the agent has nothing left to do.
	asked chan struct{}

	mu      sync.Mutex
	handled bool
	// badJSON is set once an invalid question.json was logged.
	badJSON bool
}

// openQuestions creates p's question folder, or returns nil when p can't ask
// a question: only runs on an issue found by a trigger can.
func (s *Server) openQuestions(ctx context.Context, p *preparedRun, guestToken string) *questionRun {
	if p.issue <= 0 || p.repo == "" {
		return nil
	}
	if reason := s.sharedTriggers().questions.OffReason(p.agent); reason != "" {
		if p.agent.QuestionIdentity != "" {
			clog.FromContext(ctx).Warn("questions are off for this run", "agent", p.record.Agent, "reason", reason)
		}
		return nil
	}
	root := filepath.Join(questionsRoot(s.Config.StateDir), "runs")
	if err := os.MkdirAll(root, 0o700); err != nil {
		clog.FromContext(ctx).Warn("create question folder failed", "label", p.label, "err", err)
		return nil
	}
	dir, err := os.MkdirTemp(root, p.label+"-")
	if err != nil {
		clog.FromContext(ctx).Warn("create question folder failed", "label", p.label, "err", err)
		return nil
	}
	return &questionRun{
		s:          s,
		agentName:  p.record.Agent,
		agent:      p.agent,
		repo:       p.repo,
		issue:      p.issue,
		dir:        dir,
		guestToken: guestToken,
		asked:      make(chan struct{}),
	}
}

// reopenQuestions goes on with the question folder of a run that's picked up,
// or returns nil when it has none.
func (s *Server) reopenQuestions(ctx context.Context, p *preparedRun, dir string) *questionRun {
	if dir == "" {
		return nil
	}
	if reason := s.sharedTriggers().questions.OffReason(p.agent); reason != "" {
		clog.FromContext(ctx).Warn("questions are off for this run", "agent", p.record.Agent, "reason", reason)
		return nil
	}
	q := &questionRun{
		s:         s,
		agentName: p.record.Agent,
		agent:     p.agent,
		repo:      p.repo,
		issue:     p.issue,
		dir:       dir,
		asked:     make(chan struct{}),
	}
	// No run starts on an issue with an open question, so one is this run's.
	for _, open := range s.Questions.List(q.agentName) {
		if open.Repo != q.repo || open.Issue != q.issue {
			continue
		}
		q.handled = true
		if open.Posted() {
			close(q.asked)
		}
	}
	return q
}

// watch checks for a question every interval until stop is closed.
func (q *questionRun) watch(ctx context.Context, interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			q.check(ctx)
		}
	}
}

// check posts the run's question if it wrote one. Only the first question of
// a run is posted.
func (q *questionRun) check(ctx context.Context) {
	log := clog.FromContext(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.handled {
		return
	}
	d, err := askquestion.ReadJSON(q.dir)
	if err != nil && !q.badJSON {
		log.Warn("ignoring "+askquestion.JSONFileName, "agent", q.agentName, "repo", q.repo, "issue", q.issue, "err", err)
		q.badJSON = true
	}
	if d == nil {
		return
	}
	q.handled = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionTimeout)
	defer cancel()
	if err := q.s.sharedTriggers().questions.Ask(ctx, q.agentName, q.agent, q.repo, q.issue, *d, q.guestToken); err != nil {
		log.Warn("question not posted", "agent", q.agentName, "repo", q.repo, "issue", q.issue, "err", err)
		return
	}
	if q.asked != nil {
		close(q.asked)
	}
}

// posted reports whether the run's question was posted, false when nothing
// tells it.
func (q *questionRun) posted() bool {
	select {
	case <-q.asked:
		return true
	default:
		return false
	}
}

// start watches the question folder every interval. Call stop once the run is
// over, with whether to look for a last question.
func (q *questionRun) start(ctx context.Context, interval time.Duration) (stop func(last bool)) {
	if interval <= 0 {
		interval = defaultQuestionPoll
	}
	stopped, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		q.watch(ctx, interval, stopped)
	}()
	return func(last bool) {
		close(stopped)
		<-watched
		if last {
			q.check(ctx)
		}
	}
}

// close removes the run's question folder.
func (q *questionRun) close(ctx context.Context) {
	q.s.removeRunFolder(ctx, q.dir)
}

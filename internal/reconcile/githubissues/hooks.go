package githubissues

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// defaultPoll is how often a run's question file is read while the run is going.
const defaultPoll = 10 * time.Second

// postTimeout bounds the GitHub calls that post a question once its run is over, which can be after the run's
// context is done.
const postTimeout = time.Minute

func questionsRoot(stateDir string) string {
	return filepath.Join(stateDir, "questions")
}

// QuestionsFile returns the file that keeps the open questions.
func QuestionsFile(stateDir string) string {
	return filepath.Join(questionsRoot(stateDir), "questions.json")
}

// RunsRoot returns the folder that holds each run's question folder.
func RunsRoot(stateDir string) string {
	return filepath.Join(questionsRoot(stateDir), "runs")
}

// Hooks returns the Hooks of a run on repo's issue, or nil when agent has no questionIdentity.
func (qs *Questions) Hooks(agentName string, agent fleet.Agent, repo string, issue int) reconcile.Hooks {
	if agent.QuestionIdentity == "" {
		return nil
	}
	return qs.newRun(agentName, agent, repo, issue)
}

// Restore returns the Hooks of the run in state, which its State was saved to, or nil when the run couldn't ask.
func (qs *Questions) Restore(agentName string, agent fleet.Agent, repo string, issue int, state json.RawMessage) (reconcile.Hooks, error) {
	var saved questionState
	if err := json.Unmarshal(state, &saved); err != nil {
		return nil, err
	}
	if saved.Dir == "" {
		return nil, nil
	}
	q := qs.newRun(agentName, agent, repo, issue)
	q.dir, q.restored = saved.Dir, true
	return q, nil
}

func (qs *Questions) newRun(agentName string, agent fleet.Agent, repo string, issue int) *questionRun {
	return &questionRun{questions: qs, agentName: agentName, agent: agent, repo: repo, issue: issue, asked: make(chan struct{})}
}

// questionRun is the reconcile.Watcher of one run.
type questionRun struct {
	questions *Questions
	agentName string
	agent     fleet.Agent
	repo      string
	issue     int
	// dir is the run's question folder, empty until Before and when the run can't ask.
	dir string
	// restored is set for a run that an earlier hl-agentd left.
	restored   bool
	guestToken string

	// asked is closed once the run's question is posted: the agent has nothing left to do.
	asked chan struct{}

	mu      sync.Mutex
	handled bool
	// badJSON is set once an invalid question.json was logged.
	badJSON bool
}

type questionState struct {
	Dir string `json:"questionDir,omitempty"`
}

func (q *questionRun) State() any { return questionState{Dir: q.dir} }

// Before gives the run the question tool and its folder. When it can't, the run goes on without them.
func (q *questionRun) Before(ctx context.Context) (reconcile.Extras, error) {
	if q.off(ctx) {
		return reconcile.Extras{}, nil
	}
	dir, err := q.openDir()
	if err != nil {
		clog.FromContext(ctx).Warn("create question folder failed", "label", reconcile.IssueRunLabel(q.issue), "err", err)
		return reconcile.Extras{}, nil
	}
	q.dir = dir
	return reconcile.Extras{
		Folders: []reconcile.Folder{{Name: "question folder", HostPath: dir, GuestPath: askquestion.GuestDir}},
		Tools:   []tool.Tool{askquestion.Tool},
	}, nil
}

// off reports whether the agent can't ask questions, and logs why.
func (q *questionRun) off(ctx context.Context) bool {
	reason := q.questions.offReason(q.agent)
	if reason != "" {
		clog.FromContext(ctx).Warn("questions are off for this run", "agent", q.agentName, "reason", reason)
	}
	return reason != ""
}

func (q *questionRun) openDir() (string, error) {
	root := RunsRoot(q.questions.StateDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, reconcile.IssueRunLabel(q.issue)+"-")
}

// Watch posts the run's question soon after the agent asked it, which ends the run.
func (q *questionRun) Watch(ctx context.Context, guestToken string) (done <-chan struct{}, stop func(last bool) bool) {
	if q.dir == "" || q.restored && q.off(ctx) {
		return nil, func(bool) bool { return false }
	}
	q.guestToken = guestToken
	if q.restored {
		q.findAsked()
	}
	interval := q.questions.Poll
	if interval <= 0 {
		interval = defaultPoll
	}
	stopped, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		q.poll(ctx, interval, stopped)
	}()
	return q.asked, func(last bool) bool {
		close(stopped)
		<-watched
		if last {
			q.check(ctx)
		}
		return q.posted()
	}
}

// findAsked looks for the question that the run asked before a restart. No run starts on an issue with an open
// question, so one is this run's.
func (q *questionRun) findAsked() {
	for _, open := range q.questions.Store.List(q.agentName) {
		if open.Repo != q.repo || open.Issue != q.issue {
			continue
		}
		q.handled = true
		if open.Posted() {
			close(q.asked)
		}
	}
}

// poll checks for a question every interval until stop is closed.
func (q *questionRun) poll(ctx context.Context, interval time.Duration, stop <-chan struct{}) {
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

// check posts the run's question if it wrote one. Only the first question of a run is posted.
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTimeout)
	defer cancel()
	if err := q.questions.ask(ctx, q.agentName, q.agent, q.repo, q.issue, *d, q.guestToken); err != nil {
		log.Warn("question not posted", "agent", q.agentName, "repo", q.repo, "issue", q.issue, "err", err)
		return
	}
	close(q.asked)
}

func (q *questionRun) posted() bool {
	select {
	case <-q.asked:
		return true
	default:
		return false
	}
}

// After only logs: Watch already posted the question. A run that never started can have one too.
func (q *questionRun) After(ctx context.Context, end reconcile.End) {
	if end.Result == reconcile.Succeeded && q.posted() {
		clog.FromContext(ctx).Info("run ended after its question", "agent", q.agentName, "label", reconcile.IssueRunLabel(q.issue), "exitCode", end.ExitCode)
	}
}

package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// defaultQuestionPoll is how often a run's question file is read while the
// run is going.
const defaultQuestionPoll = 10 * time.Second

// maxFailedPosts is how many times posting a question can fail before it's
// dropped, so the issue isn't paused for good.
const maxFailedPosts = 3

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

// questionsOn reports whether agent can ask questions on this server.
func (s *Server) questionsOn(agent fleet.Agent) bool {
	return agent.QuestionIdentity != "" && agent.CheckQuestionIdentity() == nil &&
		s.Questions != nil && s.GitHubAuth != nil && s.Config.StateDir != "" && s.ToolBinary != ""
}

func (s *Server) issueAPI() question.API {
	if s.IssueAPI != nil {
		return s.IssueAPI
	}
	return &github.Client{}
}

func (s *Server) questionToken(ctx context.Context, agent fleet.Agent, repo string) (string, error) {
	tok, err := s.GitHubAuth.Token(ctx, repo, agent.QuestionIdentity)
	if err != nil {
		return "", fmt.Errorf("mint questionIdentity token: %w", err)
	}
	return tok, nil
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
	last    string
	// badJSON is set once an invalid question.json was logged.
	badJSON bool
}

// openQuestions creates p's question folder, or returns nil when p can't ask
// a question: only runs on an issue found by a trigger can.
func (s *Server) openQuestions(ctx context.Context, p *preparedRun, guestToken string) *questionRun {
	if p.issue <= 0 || p.repo == "" {
		return nil
	}
	if p.agent.QuestionIdentity != "" && !s.questionsOn(p.agent) {
		clog.FromContext(ctx).Warn("questions are off for this run", "agent", p.record.Agent,
			"reason", questionsOffReason(s, p.agent))
		return nil
	}
	if !s.questionsOn(p.agent) {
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
	if !s.questionsOn(p.agent) {
		clog.FromContext(ctx).Warn("questions are off for this run", "agent", p.record.Agent,
			"reason", questionsOffReason(s, p.agent))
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

func questionsOffReason(s *Server, agent fleet.Agent) string {
	switch {
	case agent.QuestionIdentity == "":
		return "the agent has no questionIdentity"
	case agent.CheckQuestionIdentity() != nil:
		return agent.CheckQuestionIdentity().Error()
	case s.GitHubAuth == nil:
		return "SPIRE GitHub auth is not configured"
	case s.ToolBinary == "":
		return "the hl-agentd binary to serve the question tool is unknown"
	default:
		return "the fleet has no state directory"
	}
}

// watch reads the question files every interval until stop is closed. A
// question.md is posted while the run is going once it reads the same twice in
// a row, so a file that's still being written isn't posted. A valid
// question.json is posted at once: it can't be valid JSON half-written.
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
			q.check(ctx, false)
		}
	}
}

// check posts the run's question if it wrote one. Only the first question of
// a run is posted. final is set once the run is over.
func (q *questionRun) check(ctx context.Context, final bool) {
	log := clog.FromContext(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.handled {
		return
	}
	d, err := question.ReadJSON(q.dir)
	if err != nil && !q.badJSON {
		log.Warn("ignoring "+question.JSONFileName, "agent", q.agentName, "repo", q.repo, "issue", q.issue, "err", err)
		q.badJSON = true
	}
	if d == nil {
		text, err := question.ReadFile(q.dir)
		if err != nil {
			log.Warn("ignoring question", "agent", q.agentName, "repo", q.repo, "issue", q.issue, "err", err)
			q.handled = true
			return
		}
		if text == "" {
			return
		}
		if !final && text != q.last {
			q.last = text
			return
		}
		d = &question.Draft{Question: text}
	}
	q.handled = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionTimeout)
	defer cancel()
	if err := q.s.ask(ctx, q.agentName, q.agent, q.repo, q.issue, *d, q.guestToken); err != nil {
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
			q.check(ctx, true)
		}
	}
}

// close removes the run's question folder.
func (q *questionRun) close(ctx context.Context) {
	q.s.removeRunFolder(ctx, q.dir)
}

// ask saves the question on repo's issue and posts it. The issue is the one
// the run was started for: nothing the agent writes chooses it.
func (s *Server) ask(ctx context.Context, agentName string, agent fleet.Agent, repo string, issue int, raw question.Draft, guestToken string) error {
	if raw.ContainsFunc(func(text string) bool { return hasGuestToken(text, guestToken) }) {
		return errors.New("the question contains the run's GitHub token")
	}
	d, err := raw.Sanitize()
	if err != nil {
		return err
	}
	nonce, err := question.NewNonce()
	if err != nil {
		return err
	}
	q := question.Question{
		Agent:          agentName,
		Repo:           repo,
		Issue:          issue,
		Nonce:          nonce,
		Text:           d.Question,
		Options:        d.Options,
		Recommendation: d.Recommendation,
		CreatedAt:      time.Now().UTC(),
	}
	added, err := s.Questions.Add(q)
	if err != nil {
		return err
	}
	if !added {
		return errors.New("the issue already has an open question")
	}
	return s.post(ctx, agent, q)
}

// post posts q's comment, unless an earlier attempt that hl-agentd didn't
// see the end of already did. A failure is kept for the next sweep to retry,
// until maxFailedPosts.
func (s *Server) post(ctx context.Context, agent fleet.Agent, q question.Question) error {
	log := clog.FromContext(ctx)
	err := s.tryPost(ctx, agent, &q)
	if err == nil {
		log.Info("posted question", "agent", q.Agent, "repo", q.Repo, "issue", q.Issue, "comment", q.CommentURL)
		return s.Questions.Update(q)
	}
	q.FailedPosts++
	if q.FailedPosts >= maxFailedPosts {
		log.Error("dropping question after failed posts", "agent", q.Agent, "repo", q.Repo, "issue", q.Issue, "attempts", q.FailedPosts)
		return errors.Join(err, s.Questions.Delete(q.Repo, q.Issue))
	}
	return errors.Join(err, s.Questions.Update(q))
}

func (s *Server) tryPost(ctx context.Context, agent fleet.Agent, q *question.Question) error {
	tok, err := s.questionToken(ctx, agent, q.Repo)
	if err != nil {
		return err
	}
	api := s.issueAPI()
	var c *github.Comment
	if q.FailedPosts > 0 {
		// The last attempt may have posted the comment and failed after.
		comments, err := api.ListComments(ctx, tok, q.Repo, q.Issue, q.CreatedAt)
		if err != nil {
			return err
		}
		for i := range comments {
			if question.HasMarker(comments[i].Body, q.Nonce) {
				c = &comments[i]
				break
			}
		}
	}
	if c == nil {
		created, err := api.CreateComment(ctx, tok, q.Repo, q.Issue, question.CommentBody(*q))
		if err != nil {
			return err
		}
		c = &created
	}
	q.CommentID = c.ID
	q.CommentURL = c.HTMLURL
	q.PostedAt = c.CreatedAt
	if q.PostedAt.IsZero() {
		q.PostedAt = time.Now().UTC()
	}
	q.Text = ""
	return nil
}

// sweepQuestions looks at agentName's open questions. It retries posts that
// failed, drops the questions whose issue is closed or whose comment is
// deleted, and records answers. It returns the labels of the issues answered,
// by repository.
func (s *Server) sweepQuestions(ctx context.Context, agentName string, agent fleet.Agent) map[string]bool {
	answered := map[string]bool{}
	for _, q := range s.Questions.List(agentName) {
		ok, err := s.sweepQuestion(ctx, agentName, agent, q)
		if err != nil {
			clog.FromContext(ctx).Warn("check question failed", "agent", agentName, "repo", q.Repo, "issue", q.Issue, "err", err)
		}
		if ok {
			answered[q.Repo+" "+reconcile.RunLabel(q.Issue)] = true
		}
	}
	return answered
}

func (s *Server) sweepQuestion(ctx context.Context, agentName string, agent fleet.Agent, q question.Question) (answered bool, _ error) {
	log := clog.FromContext(ctx)
	api := s.issueAPI()
	tok, err := s.questionToken(ctx, agent, q.Repo)
	if err != nil {
		return false, err
	}
	iss, err := api.GetIssue(ctx, tok, q.Repo, q.Issue)
	if errors.Is(err, question.ErrNotFound) || err == nil && iss.State != "open" {
		log.Info("dropping question: issue closed or gone", "agent", agentName, "repo", q.Repo, "issue", q.Issue)
		return false, s.Questions.Delete(q.Repo, q.Issue)
	}
	if err != nil {
		return false, err
	}
	if !q.Posted() {
		return false, s.post(ctx, agent, q)
	}

	asked, err := api.GetComment(ctx, tok, q.Repo, q.CommentID)
	if errors.Is(err, question.ErrNotFound) {
		log.Info("dropping question: its comment was deleted", "agent", agentName, "repo", q.Repo, "issue", q.Issue)
		return false, s.Questions.Delete(q.Repo, q.Issue)
	}
	if err != nil {
		return false, err
	}

	comments, err := api.ListComments(ctx, tok, q.Repo, q.Issue, q.PostedAt)
	if err != nil {
		return false, err
	}
	c := question.FindAnswer(comments, q.CommentID, q.PostedAt)
	if c == nil {
		return false, nil
	}
	answer, _ := question.ParseAnswer(c.Body)

	// A body that has the answer already was updated by a sweep that stopped
	// before it saw the end.
	if !question.HasDecision(iss.Body, c.HTMLURL) {
		body := question.AddDecision(iss.Body, question.Decision{
			// The comment as it reads now, in case someone edited it.
			Question:    question.TextOf(q.Agent, q.Nonce, asked.Body),
			QuestionURL: q.CommentURL,
			Answer:      question.Chosen(answer, q.Options),
			AnswerURL:   c.HTMLURL,
			Author:      c.Author,
		})
		if err := api.UpdateIssueBody(ctx, tok, q.Repo, q.Issue, body); err != nil {
			return false, err
		}
	}
	// The issue gets a fresh set of dailyAttempts for the run that follows
	// the answer. dailyCap and usageLimit still apply to it.
	if s.Quotas != nil {
		if err := s.Quotas.Reset(attemptKey(agentName, q.Repo, reconcile.RunLabel(q.Issue))); err != nil {
			return false, err
		}
	}
	if err := s.Questions.Delete(q.Repo, q.Issue); err != nil {
		return false, err
	}
	log.Info("recorded answer", "agent", agentName, "repo", q.Repo, "issue", q.Issue, "comment", c.HTMLURL)
	return true, nil
}

// questionOpen reports whether agentName has an open question on repo's
// issue with this label.
func (s *Server) questionOpen(ctx context.Context, agentName, repo, label string) bool {
	for _, q := range s.Questions.List(agentName) {
		if q.Repo == repo && reconcile.RunLabel(q.Issue) == label {
			clog.FromContext(ctx).Info("skipping work item: question open", "agent", agentName, "repo", repo, "label", label)
			return true
		}
	}
	return false
}

package githubissues

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/keylock"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// maxFailedPosts is when a question is dropped, so the issue isn't paused for good.
const maxFailedPosts = 3

// Questions makes the Sources of all agents and posts their runs' questions. Share one, because Store is one file.
type Questions struct {
	Store *QuestionStore
	// Auth mints the questionIdentity tokens. They never leave the host.
	Auth     githubauth.Minter
	Client   *github.Client
	StateDir string
	// ToolBinary serves the question tool in the microVM.
	ToolBinary string
	// Poll is how often a run is checked for a question while it's going, 10 seconds when zero.
	Poll time.Duration
	// ResetAttempts gives a work item a fresh set of dailyAttempts.
	ResetAttempts func(agentName, repo, label string) error

	// locks has a lock per Question.Key, held while the question is posted or its answer recorded, so that neither
	// happens twice.
	locks keylock.Locks
}

// Source returns the Source for an agent with a githubIssues reconciler.
func (qs *Questions) Source(agentName string, agent fleet.Agent) *Source {
	src := New(agent.Reconciler.GitHubIssues, qs.Client)
	src.hooks = func(repo string, issue int) reconcile.Hooks { return qs.Hooks(agentName, agent, repo, issue) }
	if qs.offReason(agent) == "" {
		src.questions, src.agentName, src.agent = qs, agentName, agent
	}
	return src
}

// offReason says why agent can't ask questions, or returns "" when it can.
func (qs *Questions) offReason(agent fleet.Agent) string {
	if agent.QuestionIdentity == "" {
		return "the agent has no questionIdentity"
	}
	if err := agent.CheckQuestionIdentity(); err != nil {
		return err.Error()
	}
	switch {
	case qs.Auth == nil:
		return "SPIRE GitHub auth is not configured"
	case qs.ToolBinary == "":
		return "the hl-agentd binary to serve the question tool is unknown"
	case qs.StateDir == "" || qs.Store == nil:
		return "the fleet has no state directory"
	}
	return ""
}

func (qs *Questions) token(ctx context.Context, agent fleet.Agent, repo string) (string, error) {
	tok, err := qs.Auth.Token(ctx, githubauth.TokenRequest{Repo: repo, Identity: agent.QuestionIdentity})
	if err != nil {
		return "", fmt.Errorf("mint questionIdentity token: %w", err)
	}
	return tok, nil
}

// ask posts on the issue the run was started for: nothing the agent writes chooses it.
func (qs *Questions) ask(ctx context.Context, agentName string, agent fleet.Agent, repo string, issue int, raw askquestion.Draft, guestToken string) error {
	if raw.ContainsFunc(func(text string) bool { return untrusted.HasGuestToken(text, guestToken) }) {
		return errors.New("the question contains the run's GitHub token")
	}
	d, err := raw.Sanitize()
	if err != nil {
		return err
	}
	nonce, err := NewNonce()
	if err != nil {
		return err
	}
	q := Question{
		Agent:          agentName,
		Repo:           repo,
		Issue:          issue,
		Nonce:          nonce,
		Text:           d.Question,
		Options:        d.Options,
		Recommendation: d.Recommendation,
		CreatedAt:      time.Now().UTC(),
	}
	unlock, err := qs.locks.Lock(ctx, q.Key())
	if err != nil {
		return err
	}
	defer unlock()
	added, err := qs.Store.Add(q)
	if err != nil {
		return err
	}
	if !added {
		return errors.New("the issue already has an open question")
	}
	return qs.post(ctx, agent, q)
}

// post keeps a question it couldn't post for the next sweep to retry, until maxFailedPosts.
func (qs *Questions) post(ctx context.Context, agent fleet.Agent, q Question) error {
	log := clog.FromContext(ctx)
	err := qs.tryPost(ctx, agent, &q)
	if err == nil {
		log.Info("posted question", "agent", q.Agent, "repo", q.Repo, "issue", q.Issue, "comment", q.CommentURL)
		return qs.Store.Update(q)
	}
	q.FailedPosts++
	if q.FailedPosts >= maxFailedPosts {
		log.Error("dropping question after failed posts", "agent", q.Agent, "repo", q.Repo, "issue", q.Issue, "attempts", q.FailedPosts)
		return errors.Join(err, qs.Store.Delete(q.Repo, q.Issue))
	}
	return errors.Join(err, qs.Store.Update(q))
}

func (qs *Questions) tryPost(ctx context.Context, agent fleet.Agent, q *Question) error {
	tok, err := qs.token(ctx, agent, q.Repo)
	if err != nil {
		return err
	}
	var c *github.Comment
	if q.FailedPosts > 0 {
		// The last attempt may have posted the comment and failed after.
		comments, err := qs.Client.ListComments(ctx, tok, q.Repo, q.Issue, q.CreatedAt)
		if err != nil {
			return err
		}
		for i := range comments {
			if HasMarker(comments[i].Body, q.Nonce) {
				c = &comments[i]
				break
			}
		}
	}
	if c == nil {
		created, err := qs.Client.CreateComment(ctx, tok, q.Repo, q.Issue, CommentBody(*q))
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

// sweep returns the item keys of the issues whose answers it recorded.
func (qs *Questions) sweep(ctx context.Context, agentName string, agent fleet.Agent) []string {
	var answered []string
	for _, q := range qs.Store.List(agentName) {
		ok, err := qs.sweepOne(ctx, agentName, agent, q)
		if err != nil {
			clog.FromContext(ctx).Warn("check question failed", "agent", agentName, "repo", q.Repo, "issue", q.Issue, "err", err)
		}
		if ok {
			answered = append(answered, reconcile.ItemKey(q.Repo, reconcile.IssueRunLabel(q.Issue)))
		}
	}
	return answered
}

func (qs *Questions) sweepOne(ctx context.Context, agentName string, agent fleet.Agent, q Question) (answered bool, _ error) {
	log := clog.FromContext(ctx)
	unlock, err := qs.locks.Lock(ctx, q.Key())
	if err != nil {
		return false, err
	}
	defer unlock()
	// It can have been posted, answered or replaced since the caller read it.
	q, ok := qs.Store.Get(q.Repo, q.Issue)
	if !ok || q.Agent != agentName {
		return false, nil
	}
	tok, err := qs.token(ctx, agent, q.Repo)
	if err != nil {
		return false, err
	}
	iss, err := qs.Client.GetIssue(ctx, tok, q.Repo, q.Issue)
	if errors.Is(err, github.ErrNotFound) || err == nil && iss.State != "open" {
		log.Info("dropping question: issue closed or gone", "agent", agentName, "repo", q.Repo, "issue", q.Issue)
		return false, qs.Store.Delete(q.Repo, q.Issue)
	}
	if err != nil {
		return false, err
	}
	if !q.Posted() {
		return false, qs.post(ctx, agent, q)
	}

	asked, err := qs.Client.GetComment(ctx, tok, q.Repo, q.CommentID)
	if errors.Is(err, github.ErrNotFound) {
		log.Info("dropping question: its comment was deleted", "agent", agentName, "repo", q.Repo, "issue", q.Issue)
		return false, qs.Store.Delete(q.Repo, q.Issue)
	}
	if err != nil {
		return false, err
	}

	comments, err := qs.Client.ListComments(ctx, tok, q.Repo, q.Issue, q.PostedAt)
	if err != nil {
		return false, err
	}
	c := FindAnswer(comments, q.CommentID, q.PostedAt)
	if c == nil {
		return false, nil
	}
	answer, _ := ParseAnswer(c.Body)

	// An earlier sweep may have updated the body and stopped after.
	if !HasDecision(iss.Body, c.HTMLURL) {
		body := AddDecision(iss.Body, Decision{
			// The comment as it reads now, in case someone edited it.
			Question:    QuestionText(q.Agent, q.Nonce, asked.Body),
			QuestionURL: q.CommentURL,
			Answer:      Chosen(answer, q.Options),
			AnswerURL:   c.HTMLURL,
			Author:      c.Author,
		})
		if err := qs.Client.UpdateIssueBody(ctx, tok, q.Repo, q.Issue, body); err != nil {
			return false, err
		}
	}
	// The run that follows the answer gets fresh dailyAttempts. rateLimits and usageLimit still apply to it.
	if err := qs.ResetAttempts(agentName, q.Repo, reconcile.IssueRunLabel(q.Issue)); err != nil {
		return false, err
	}
	if err := qs.Store.Delete(q.Repo, q.Issue); err != nil {
		return false, err
	}
	log.Info("recorded answer", "agent", agentName, "repo", q.Repo, "issue", q.Issue, "comment", c.HTMLURL)
	return true, nil
}

func (qs *Questions) isOpen(ctx context.Context, agentName, repo, label string) bool {
	for _, q := range qs.Store.List(agentName) {
		if q.Repo == repo && reconcile.IssueRunLabel(q.Issue) == label {
			clog.FromContext(ctx).Info("skipping work item: question open", "agent", agentName, "repo", repo, "label", label)
			return true
		}
	}
	return false
}

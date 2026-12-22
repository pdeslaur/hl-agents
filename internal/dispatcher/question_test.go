package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	qRepo  = "example/app"
	qIssue = 42
)

// fakeIssues is GitHub with one issue, qRepo#qIssue.
type fakeIssues struct {
	mu       sync.Mutex
	state    string
	body     string
	comments []github.Comment
	nextID   int64
	tokens   map[string]bool
	posts    []string
	// failCreate fails that many comment posts. With postAnyway, the
	// comment is posted before the call fails, as after a timeout.
	failCreate int
	postAnyway bool
	// posted is closed at the first post.
	posted chan struct{}
}

func newFakeIssues() *fakeIssues {
	return &fakeIssues{
		state:  "open",
		body:   "Add a flag.\n\n<details>\n<summary>Notes</summary>\n\nhidden\n</details>\n",
		nextID: 100,
		tokens: map[string]bool{},
		posted: make(chan struct{}),
	}
}

func (f *fakeIssues) check(token, repo string, issue int) error {
	f.tokens[token] = true
	if repo != qRepo || issue != qIssue {
		return fmt.Errorf("unexpected issue %s#%d", repo, issue)
	}
	return nil
}

func (f *fakeIssues) GetIssue(_ context.Context, token, repo string, issue int) (github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(token, repo, issue); err != nil {
		return github.Issue{}, err
	}
	return github.Issue{State: f.state, Body: f.body}, nil
}

func (f *fakeIssues) UpdateIssueBody(_ context.Context, token, repo string, issue int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(token, repo, issue); err != nil {
		return err
	}
	f.body = body
	return nil
}

func (f *fakeIssues) add(author, assoc, body string) github.Comment {
	f.nextID++
	c := github.Comment{
		ID:                f.nextID,
		Body:              body,
		HTMLURL:           fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", qRepo, qIssue, f.nextID),
		Author:            author,
		AuthorAssociation: assoc,
		CreatedAt:         time.Now().UTC(),
	}
	f.comments = append(f.comments, c)
	return c
}

func (f *fakeIssues) comment(author, assoc, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	time.Sleep(time.Millisecond)
	f.add(author, assoc, body)
}

func (f *fakeIssues) CreateComment(_ context.Context, token, repo string, issue int, body string) (github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(token, repo, issue); err != nil {
		f.posts = append(f.posts, "WRONG ISSUE")
		return github.Comment{}, err
	}
	if f.failCreate > 0 {
		f.failCreate--
		if f.postAnyway {
			f.add("hl-agents[bot]", "NONE", body)
			f.posts = append(f.posts, body)
		}
		return github.Comment{}, errors.New("github api 502 Bad Gateway")
	}
	c := f.add("hl-agents[bot]", "NONE", body)
	f.posts = append(f.posts, body)
	if len(f.posts) == 1 {
		close(f.posted)
	}
	return c, nil
}

func (f *fakeIssues) GetComment(_ context.Context, token, repo string, id int64) (github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[token] = true
	for _, c := range f.comments {
		if c.ID == id {
			return c, nil
		}
	}
	return github.Comment{}, question.ErrNotFound
}

func (f *fakeIssues) ListComments(_ context.Context, token, repo string, issue int, since time.Time) ([]github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(token, repo, issue); err != nil {
		return nil, err
	}
	var out []github.Comment
	for _, c := range f.comments {
		if !c.CreatedAt.Before(since) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeIssues) edit(id int64, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.comments {
		if f.comments[i].ID == id {
			f.comments[i].Body = body
		}
	}
}

func (f *fakeIssues) remove(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.comments {
		if f.comments[i].ID == id {
			f.comments = append(f.comments[:i], f.comments[i+1:]...)
			return
		}
	}
}

func (f *fakeIssues) snapshot() (posts []string, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posts...), f.body
}

// identMinter mints "tok-<identity>".
type identMinter struct{}

func (identMinter) Token(_ context.Context, _, identity string) (string, error) {
	return "tok-" + identity, nil
}

// askRunner asks ask with two options, unless it's empty.
type askRunner struct {
	mu   sync.Mutex
	ask  string
	reqs []runner.RunRequest
	// write, when set, replaces how the question is written.
	write func(dir string) error
	// wait, when set, keeps the run going until it's closed.
	wait <-chan struct{}
	// interactive keeps the run going until the dispatcher closes it with
	// req.Close, as an interactive session that stopped its turn would.
	interactive bool
	// exitCode is what the agent exits with.
	exitCode int
	// onRun, when set, inspects req while the run's files still exist.
	onRun func(runner.RunRequest)
}

func (r *askRunner) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	ask, write, wait, interactive, exitCode, onRun := r.ask, r.write, r.wait, r.interactive, r.exitCode, r.onRun
	r.mu.Unlock()
	if onRun != nil {
		onRun(req)
	}
	if m, ok := mountAt(req, question.GuestDir); ok {
		switch {
		case write != nil:
			if err := write(m.HostPath); err != nil {
				return runner.RunResult{}, err
			}
		case ask != "":
			raw, err := json.Marshal(question.Draft{Question: ask, Options: []string{"Yes", "No"}, Recommendation: 1})
			if err != nil {
				return runner.RunResult{}, err
			}
			if err := writeJSON(string(raw))(m.HostPath); err != nil {
				return runner.RunResult{}, err
			}
		}
	}
	if wait != nil {
		<-wait
	}
	if interactive {
		select {
		case <-req.Close:
			return runner.RunResult{SessionID: "s", BlockID: "b", ExitCode: 1, Closed: true}, nil
		case <-time.After(5 * time.Second):
			return runner.RunResult{SessionID: "s", BlockID: "b", ExitCode: 1}, errors.New("session reached its time limit")
		}
	}
	return runner.RunResult{SessionID: "s", BlockID: "b", ExitCode: exitCode}, nil
}

func (r *askRunner) runs() []runner.RunRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runner.RunRequest(nil), r.reqs...)
}

// issueSource yields qRepo#qIssue with the body the fake GitHub has now.
type issueSource struct{ gh *fakeIssues }

func (s issueSource) Next(_ context.Context, _ []string, _ reconcile.TokenFunc, skip reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	label := reconcile.RunLabel(qIssue)
	if skip(qRepo, label) {
		return nil, nil
	}
	_, body := s.gh.snapshot()
	iss := &reconcile.Issue{Number: qIssue, Title: "Add a flag", Body: body}
	return &reconcile.WorkItem{Repo: qRepo, Label: label, Branch: "agent/" + label, Issue: iss, Data: iss}, nil
}

func questionAgent() fleet.Agent {
	return fleet.Agent{
		Image:            "ghcr.io/example/agent:latest",
		Repos:            []string{qRepo},
		DailyCap:         10,
		DailyAttempts:    2,
		STSIdentity:      "runner",
		QuestionIdentity: "asker",
		Trigger:          &fleet.Trigger{GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "agent"}},
		Prompt:           "Work on #{{.Issue.Number}}.\n{{.Issue.Body}}",
	}
}

// newQuestionServer returns a server whose state is in stateDir, as if
// hl-agentd started again on it.
func newQuestionServer(t *testing.T, stateDir string, agent fleet.Agent, gh *fakeIssues, r runner.Runner) *Server {
	t.Helper()
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := question.Open(QuestionsFile(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		Config: fleet.Config{
			WorkDir:  filepath.Join(stateDir, "work"),
			StateDir: stateDir,
			Agents:   map[string]fleet.Agent{"worker": agent},
		},
		Runner:       r,
		Quotas:       qs,
		GitHubAuth:   identMinter{},
		Questions:    store,
		ToolBinary:   "/opt/hl-agents/bin/hl-agentd",
		IssueAPI:     gh,
		questionPoll: time.Hour,
		SourceFor: func(*fleet.Trigger) (reconcile.Source, error) {
			return issueSource{gh}, nil
		},
	}
}

func reconcileOnce(t *testing.T, s *Server) *RunRecord {
	t.Helper()
	rec, err := s.Reconcile(context.Background(), "worker", false)
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	return rec
}

func TestQuestionAskedAndAnswered(t *testing.T) {
	stateDir := t.TempDir()
	gh := newFakeIssues()
	r := &askRunner{ask: "Should the flag be --foo or --bar? cc @admin <!-- hidden -->\n"}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)

	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("first sweep started no run")
	}

	// The question is posted on the run's issue, sanitized, with the
	// questionIdentity token, which the microVM never gets.
	posts, _ := gh.snapshot()
	if len(posts) != 1 {
		t.Fatalf("posts = %q, want one", posts)
	}
	if !strings.Contains(posts[0], "--foo or --bar? cc @\u200badmin &lt;!-- hidden -->") {
		t.Errorf("question not sanitized:\n%s", posts[0])
	}
	if !gh.tokens["tok-asker"] || gh.tokens["tok-runner"] {
		t.Errorf("GitHub tokens used = %v, want only tok-asker", gh.tokens)
	}
	req := r.runs()[0]
	if req.ExtraEnv["GH_TOKEN"] != "tok-runner" {
		t.Errorf("guest GH_TOKEN = %q", req.ExtraEnv["GH_TOKEN"])
	}
	if strings.Contains(fmt.Sprint(req), "tok-asker") {
		t.Error("the run request carries the questionIdentity token")
	}
	qMount, ok := mountAt(req, question.GuestDir)
	if !ok {
		t.Fatal("no question folder mounted")
	}
	// The agent asks with the tool hl-agentd's binary serves in the guest,
	// and learns when to ask from its system prompt, not its prompt.
	if tool, ok := mountAt(req, question.ToolBinary); !ok || tool.HostPath != "/opt/hl-agents/bin/hl-agentd" || !tool.ReadOnly || tool.Relabel != runner.RelabelNone {
		t.Errorf("tool binary mount = %+v (ok=%v)", tool, ok)
	}
	if n := len(req.Command); n < 3 || !strings.HasPrefix(req.Command[n-3], "--mcp-config=") ||
		req.Command[n-2] != "--append-system-prompt" || req.Command[n-1] != question.Instructions {
		t.Errorf("command doesn't add the question tool: %q", req.Command)
	}
	if !strings.HasPrefix(req.Command[0], "Work on #42.") {
		t.Errorf("prompt isn't first: %q", req.Command)
	}
	if _, err := os.Lstat(qMount.HostPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("question folder kept after the run: %v", err)
	}

	// The issue isn't retried while the question is open, even though it
	// has an attempt left today.
	r.ask = ""
	if rec := reconcileOnce(t, srv); rec != nil {
		t.Fatalf("sweep with an open question started %+v", rec)
	}

	// After a restart, the question is still open and isn't posted again.
	srv = newQuestionServer(t, stateDir, questionAgent(), gh, r)
	if rec := reconcileOnce(t, srv); rec != nil {
		t.Fatalf("sweep after restart started %+v", rec)
	}
	if posts, _ := gh.snapshot(); len(posts) != 1 {
		t.Fatalf("posts after restart = %d, want 1", len(posts))
	}

	// Answers that don't count.
	gh.comment("stranger", "NONE", "/answer use --evil")
	gh.comment("contrib", "CONTRIBUTOR", "/answer use --evil")
	gh.comment("owner", "OWNER", "I'd say /answer --evil")
	if rec := reconcileOnce(t, srv); rec != nil {
		t.Fatalf("an answer that doesn't count started %+v", rec)
	}

	// An answer from a collaborator is recorded in the visible part of the
	// body and starts a fresh run that sees it.
	gh.comment("octocat", "COLLABORATOR", "/answer option 1: --foo")
	rec := reconcileOnce(t, srv)
	if rec == nil {
		t.Fatal("the answer started no run")
	}
	_, body := gh.snapshot()
	decisions := strings.Index(body, "## Decisions")
	details := strings.Index(body, "<details>")
	if decisions < 0 || decisions > details || !strings.HasPrefix(body, "Add a flag.\n\n") ||
		!strings.HasSuffix(body, "<details>\n<summary>Notes</summary>\n\nhidden\n</details>\n") {
		t.Fatalf("issue body =\n%s", body)
	}
	if !strings.Contains(body, "> option 1: --foo") || strings.Contains(body, "--evil") {
		t.Errorf("decision not recorded as expected:\n%s", body)
	}
	fresh := r.runs()[len(r.runs())-1]
	if !strings.Contains(fresh.Command[0], "option 1: --foo") {
		t.Errorf("fresh run's prompt doesn't have the answer: %q", fresh.Command)
	}
	if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
		t.Error("question still open after its answer")
	}
	// The fresh run got a fresh set of dailyAttempts.
	if got := srv.Quotas.Counts()[attemptKey("worker", qRepo, "issue-42")]; got != 1 {
		t.Errorf("attempts after the answer = %d, want 1", got)
	}
	if got := srv.Quotas.Counts()["worker"]; got != 2 {
		t.Errorf("dailyCap count = %d, want 2", got)
	}
}

func TestQuestionAnswerStillObeysDailyCap(t *testing.T) {
	stateDir := t.TempDir()
	gh := newFakeIssues()
	agent := questionAgent()
	agent.DailyCap = 1
	r := &askRunner{ask: "Which flag?"}
	srv := newQuestionServer(t, stateDir, agent, gh, r)
	reconcileOnce(t, srv)

	gh.comment("octocat", "OWNER", "/answer --foo")
	_, err := srv.Reconcile(context.Background(), "worker", false)
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Reconcile() err = %v, want ErrQuotaExceeded", err)
	}
	if len(r.runs()) != 1 {
		t.Fatalf("runs = %d, want 1", len(r.runs()))
	}
	// The answer is recorded all the same, once.
	if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
		t.Error("question still open")
	}
	_, body := gh.snapshot()
	if strings.Count(body, "> --foo") != 1 {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionAnswerRecordedOnce(t *testing.T) {
	// A sweep that updated the body and stopped before it dropped the
	// question doesn't record the answer twice.
	stateDir := t.TempDir()
	gh := newFakeIssues()
	r := &askRunner{ask: "Which flag?"}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)
	reconcileOnce(t, srv)
	q, _ := srv.Questions.Get(qRepo, qIssue)
	gh.comment("octocat", "OWNER", "/answer --foo")

	r.ask = ""
	reconcileOnce(t, srv)
	if err := srv.Questions.Update(q); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, srv)
	if _, body := gh.snapshot(); strings.Count(body, "> --foo") != 1 {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionFailedPost(t *testing.T) {
	t.Run("retried at the next sweep", func(t *testing.T) {
		gh := newFakeIssues()
		gh.failCreate = 1
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		reconcileOnce(t, srv)
		q, ok := srv.Questions.Get(qRepo, qIssue)
		if !ok || q.Posted() || q.FailedPosts != 1 {
			t.Fatalf("question after a failed post = %+v, %v", q, ok)
		}
		r.ask = ""
		if rec := reconcileOnce(t, srv); rec != nil {
			t.Fatalf("issue retried while its question is pending: %+v", rec)
		}
		if posts, _ := gh.snapshot(); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1", len(posts))
		}
		if q, _ := srv.Questions.Get(qRepo, qIssue); !q.Posted() || q.Text != "" {
			t.Fatalf("question after retry = %+v", q)
		}
	})

	t.Run("posted despite the error", func(t *testing.T) {
		gh := newFakeIssues()
		gh.failCreate, gh.postAnyway = 1, true
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		reconcileOnce(t, srv)
		r.ask = ""
		reconcileOnce(t, srv)
		if posts, _ := gh.snapshot(); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1: the comment was posted twice", len(posts))
		}
		if q, _ := srv.Questions.Get(qRepo, qIssue); !q.Posted() {
			t.Fatalf("question not adopted: %+v", q)
		}
	})

	t.Run("dropped after repeated failures", func(t *testing.T) {
		gh := newFakeIssues()
		gh.failCreate = maxFailedPosts
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		reconcileOnce(t, srv)
		r.ask = ""
		for i := 1; i < maxFailedPosts; i++ {
			if rec := reconcileOnce(t, srv); rec != nil && i < maxFailedPosts-1 {
				t.Fatalf("sweep %d started %+v", i, rec)
			}
		}
		if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
			t.Fatal("question kept after repeated failures")
		}
	})
}

func TestQuestionDropped(t *testing.T) {
	for name, change := range map[string]func(gh *fakeIssues, id int64){
		"issue closed":    func(gh *fakeIssues, _ int64) { gh.mu.Lock(); gh.state = "closed"; gh.mu.Unlock() },
		"comment deleted": func(gh *fakeIssues, id int64) { gh.remove(id) },
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeIssues()
			r := &askRunner{ask: "Which flag?"}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			q, _ := srv.Questions.Get(qRepo, qIssue)
			change(gh, q.CommentID)
			r.ask = ""
			reconcileOnce(t, srv)
			if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
				t.Fatal("question still open")
			}
			if _, body := gh.snapshot(); strings.Contains(body, "Decisions") {
				t.Errorf("body changed:\n%s", body)
			}
		})
	}
}

func TestQuestionEdited(t *testing.T) {
	// Someone removed a private detail from the question: the decision
	// copies the question as it reads now.
	gh := newFakeIssues()
	r := &askRunner{ask: "Use the key sk-secret or a new one?"}
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
	reconcileOnce(t, srv)
	q, _ := srv.Questions.Get(qRepo, qIssue)
	posts, _ := gh.snapshot()
	gh.edit(q.CommentID, strings.Replace(posts[0], "sk-secret", "[redacted]", 1))
	gh.comment("octocat", "OWNER", "/answer a new one")
	r.ask = ""
	reconcileOnce(t, srv)
	_, body := gh.snapshot()
	if strings.Contains(body, "sk-secret") || !strings.Contains(body, "> Use the key [redacted] or a new one?") {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionAskedWhileRunning(t *testing.T) {
	gh := newFakeIssues()
	wait := make(chan struct{})
	r := &askRunner{ask: "Which flag?", wait: wait}
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
	srv.questionPoll = 5 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		reconcileOnce(t, srv)
	}()
	select {
	case <-gh.posted:
	case <-time.After(5 * time.Second):
		t.Fatal("question not posted while the run was going")
	}
	close(wait)
	<-done
	if posts, _ := gh.snapshot(); len(posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(posts))
	}
}

// TestQuestionEndsRun checks that a run that asked its question succeeds:
// an interactive session is closed once the question is posted, without
// waiting for its time limit, and an exit code doesn't make it fail.
func TestQuestionEndsRun(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		gh := newFakeIssues()
		r := &askRunner{ask: "Which flag?", interactive: true}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		srv.questionPoll = 5 * time.Millisecond
		rec := reconcileOnce(t, srv)
		if rec == nil || rec.Status != "succeeded" || rec.Error != "" {
			t.Fatalf("run = %+v, want succeeded", rec)
		}
		if posts, _ := gh.snapshot(); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1", len(posts))
		}
	})

	t.Run("closeAfter off", func(t *testing.T) {
		agent := questionAgent()
		agent.CloseAfter = "off"
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), agent, newFakeIssues(), r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "succeeded" {
			t.Fatalf("run = %+v, want succeeded", rec)
		}
		if r.runs()[0].Close != nil {
			t.Error("closeAfter off, but the session closes after the question")
		}
	})

	t.Run("exit code", func(t *testing.T) {
		gh := newFakeIssues()
		r := &askRunner{ask: "Which flag?", exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "succeeded" {
			t.Fatalf("run = %+v, want succeeded", rec)
		}
	})

	t.Run("no question", func(t *testing.T) {
		r := &askRunner{exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), newFakeIssues(), r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "failed" {
			t.Fatalf("run = %+v, want failed", rec)
		}
	})

	t.Run("question refused", func(t *testing.T) {
		r := &askRunner{ask: "Is tok-runner the right token?", exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), newFakeIssues(), r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "failed" {
			t.Fatalf("run = %+v, want failed", rec)
		}
	})
}

func TestQuestionRefused(t *testing.T) {
	for name, ask := range map[string]string{
		"too large":    strings.Repeat("a", question.MaxSize+1),
		"guest token":  "Is tok-runner the right token?",
		"only spaces":  " \n\t",
		"only control": "\x00\x01",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeIssues()
			r := &askRunner{ask: ask}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			if posts, _ := gh.snapshot(); len(posts) != 0 {
				t.Fatalf("posted %q", posts)
			}
			if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
				t.Fatal("question saved")
			}
		})
	}
}

func TestQuestionsOff(t *testing.T) {
	for name, edit := range map[string]func(*fleet.Agent){
		"no questionIdentity":        func(a *fleet.Agent) { a.QuestionIdentity = "" },
		"same identity as the run's": func(a *fleet.Agent) { a.QuestionIdentity = a.STSIdentity },
		"no tool binary":             nil,
	} {
		t.Run(name, func(t *testing.T) {
			agent := questionAgent()
			if edit != nil {
				edit(&agent)
			}
			gh := newFakeIssues()
			r := &askRunner{ask: "Which flag?"}
			srv := newQuestionServer(t, t.TempDir(), agent, gh, r)
			if edit == nil {
				srv.ToolBinary = ""
			}
			reconcileOnce(t, srv)
			runs := r.runs()
			_, hasQ := mountAt(runs[0], question.GuestDir)
			_, hasTool := mountAt(runs[0], question.ToolBinary)
			if len(runs) != 1 || hasQ || hasTool ||
				slices.Contains(runs[0].Command, "--append-system-prompt") || slices.ContainsFunc(runs[0].Command, isMCPConfig) {
				t.Fatalf("runs = %+v, want one without a question folder, tool or instructions", runs)
			}
			if posts, _ := gh.snapshot(); len(posts) != 0 || len(gh.tokens) != 0 {
				t.Fatalf("GitHub used: posts %q, tokens %v", posts, gh.tokens)
			}
		})
	}

	t.Run("runs started by hand", func(t *testing.T) {
		gh := newFakeIssues()
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		if _, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "worker", Label: "issue-42"}); err != nil {
			t.Fatal(err)
		}
		runs := r.runs()
		_, hasQ := mountAt(runs[0], question.GuestDir)
		_, hasTool := mountAt(runs[0], question.ToolBinary)
		if hasQ || hasTool || slices.ContainsFunc(runs[0].Command, isMCPConfig) {
			t.Fatal("a run without an issue got a question folder or tool")
		}
	})
}

func isMCPConfig(arg string) bool { return strings.HasPrefix(arg, "--mcp-config") }

// writeJSON returns a write func for askRunner that writes content to the
// run's question.json.
func writeJSON(content string) func(dir string) error {
	return func(dir string) error {
		return os.WriteFile(filepath.Join(dir, question.JSONFileName), []byte(content), 0o644)
	}
}

const optionsJSON = `{
	"question": "How should the config be shared with @admin's guest?",
	"options": ["Mount the config folder read-only", "Bake it into the images", "Fetch it at startup"],
	"recommendation": 2
}`

func TestQuestionWithOptions(t *testing.T) {
	stateDir := t.TempDir()
	gh := newFakeIssues()
	r := &askRunner{write: writeJSON(optionsJSON)}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)
	reconcileOnce(t, srv)

	posts, _ := gh.snapshot()
	if len(posts) != 1 {
		t.Fatalf("posts = %q, want one", posts)
	}
	for _, want := range []string{
		"**Question:** How should the config be shared with @\u200badmin's guest?\n\n",
		"1. Mount the config folder read-only\n2. Bake it into the images (recommended)\n3. Fetch it at startup\n\n",
		"Reply with `/answer <number>` and any extra notes.",
	} {
		if !strings.Contains(posts[0], want) {
			t.Errorf("comment doesn't have %q:\n%s", want, posts[0])
		}
	}

	// The options outlive a restart, to read the answer by number.
	r.write = nil
	srv = newQuestionServer(t, stateDir, questionAgent(), gh, r)
	gh.comment("octocat", "OWNER", "/answer 2 keep it small")
	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("the answer started no run")
	}
	_, body := gh.snapshot()
	if !strings.Contains(body, "> Option 2: Bake it into the images\n>\n> keep it small\n") {
		t.Errorf("decision not recorded as the option:\n%s", body)
	}
}

func TestQuestionWithOptionsAnsweredFreely(t *testing.T) {
	for answer, want := range map[string]string{
		"/answer 4":                  "> 4\n",
		"/answer None, ask me later": "> None, ask me later\n",
		"/answer 1":                  "> Option 1: Mount the config folder read-only\n",
	} {
		t.Run(answer, func(t *testing.T) {
			gh := newFakeIssues()
			r := &askRunner{write: writeJSON(optionsJSON)}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			r.write = nil
			gh.comment("octocat", "OWNER", answer)
			reconcileOnce(t, srv)
			if _, body := gh.snapshot(); !strings.Contains(body, want) {
				t.Errorf("issue body doesn't have %q:\n%s", want, body)
			}
		})
	}
}

func TestQuestionPostedAtFirstValidRead(t *testing.T) {
	gh := newFakeIssues()
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, &askRunner{})
	q := &questionRun{s: srv, agentName: "worker", agent: questionAgent(), repo: qRepo, issue: qIssue, dir: t.TempDir()}
	for _, step := range []struct {
		content string
		posts   int
	}{
		{`not json`, 0},
		{optionsJSON, 1},
	} {
		if err := writeJSON(step.content)(q.dir); err != nil {
			t.Fatal(err)
		}
		q.check(context.Background())
		if posts, _ := gh.snapshot(); len(posts) != step.posts {
			t.Fatalf("posts after reading %q = %d, want %d", step.content, len(posts), step.posts)
		}
	}
}

func TestQuestionMarkdownFileIgnored(t *testing.T) {
	gh := newFakeIssues()
	r := &askRunner{write: func(dir string) error {
		return os.WriteFile(filepath.Join(dir, "question.md"), []byte("Which flag?"), 0o644)
	}}
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
	reconcileOnce(t, srv)
	if posts, _ := gh.snapshot(); len(posts) != 0 {
		t.Errorf("posts = %q, want none", posts)
	}
	if q, ok := srv.Questions.Get(qRepo, qIssue); ok {
		t.Errorf("saved question = %+v, want none", q)
	}
	if got, ok := r.runs()[0].ExtraEnv["HL_AGENTS_QUESTION_FILE"]; ok {
		t.Errorf("HL_AGENTS_QUESTION_FILE = %q, want it unset", got)
	}
}

// TestSavedQuestionWithoutOptions covers questions saved by a version of
// hl-agentd that let agents ask without options.
func TestSavedQuestionWithoutOptions(t *testing.T) {
	const saved = `[{"agent": "worker", "repo": "example/app", "issue": 42, "nonce": "n1", "createdAt": "2026-12-19T10:00:00Z", %s}]`
	start := func(t *testing.T, gh *fakeIssues, fields string) *Server {
		t.Helper()
		stateDir := t.TempDir()
		path := QuestionsFile(stateDir)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, fmt.Appendf(nil, saved, fields), 0o600); err != nil {
			t.Fatal(err)
		}
		return newQuestionServer(t, stateDir, questionAgent(), gh, &askRunner{})
	}
	answer := func(t *testing.T, gh *fakeIssues, srv *Server) {
		t.Helper()
		gh.comment("octocat", "OWNER", "/answer 2 flags")
		if rec := reconcileOnce(t, srv); rec == nil {
			t.Fatal("the answer started no run")
		}
		_, body := gh.snapshot()
		for _, want := range []string{"> Which flag?\n", "> 2 flags\n"} {
			if !strings.Contains(body, want) {
				t.Errorf("issue body doesn't have %q:\n%s", want, body)
			}
		}
	}

	t.Run("not posted", func(t *testing.T) {
		gh := newFakeIssues()
		srv := start(t, gh, `"text": "Which flag?"`)
		if rec := reconcileOnce(t, srv); rec != nil {
			t.Fatalf("sweep with an open question started %+v", rec)
		}
		posts, _ := gh.snapshot()
		if len(posts) != 1 || !strings.Contains(posts[0], "\n\nWhich flag?\n\n") || strings.Contains(posts[0], "/answer <number>") {
			t.Fatalf("posts = %q, want one with the question and no options", posts)
		}
		answer(t, gh, srv)
	})

	t.Run("posted", func(t *testing.T) {
		gh := newFakeIssues()
		c := gh.add("hl-agents[bot]", "NONE", question.CommentBody(question.Question{Agent: "worker", Nonce: "n1", Text: "Which flag?"}))
		srv := start(t, gh, fmt.Sprintf(`"commentId": %d, "commentUrl": %q, "postedAt": %q`, c.ID, c.HTMLURL, c.CreatedAt.Format(time.RFC3339Nano)))
		answer(t, gh, srv)
		if posts, _ := gh.snapshot(); len(posts) != 0 {
			t.Errorf("posts = %q, want none: the question was posted already", posts)
		}
	})
}

func TestQuestionWithOptionsRefused(t *testing.T) {
	for name, write := range map[string]func(dir string) error{
		"malformed":                writeJSON(`{"question": "Q?", "options": ["a",`),
		"too many options":         writeJSON(`{"question": "Q?", "options": ["a", "b", "c", "d", "e", "f"], "recommendation": 1}`),
		"bad recommendation":       writeJSON(`{"question": "Q?", "options": ["a", "b"], "recommendation": 3}`),
		"guest token in an option": writeJSON(`{"question": "Q?", "options": ["a", "use tok-runner"], "recommendation": 1}`),
		"option left empty":        writeJSON(`{"question": "Q?", "options": ["a", "\u0000"], "recommendation": 1}`),
		"symlink": func(dir string) error {
			secret := filepath.Join(dir, "..", "secret.json")
			if err := os.WriteFile(secret, []byte(optionsJSON), 0o600); err != nil {
				return err
			}
			return os.Symlink(secret, filepath.Join(dir, question.JSONFileName))
		},
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeIssues()
			r := &askRunner{write: write}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			if posts, _ := gh.snapshot(); len(posts) != 0 {
				t.Fatalf("posted %q", posts)
			}
			if _, ok := srv.Questions.Get(qRepo, qIssue); ok {
				t.Fatal("question saved")
			}
		})
	}
}

func TestAgyQuestionAskedAndAnswered(t *testing.T) {
	stateDir := t.TempDir()
	gh := newFakeIssues()
	agent := questionAgent()
	agent.CLI = "agy"
	agent.Command = []string{"agy", "-p"}

	var seenMCP string
	r := &askRunner{
		write: writeJSON(optionsJSON),
		onRun: func(req runner.RunRequest) {
			if m, ok := mountAt(req, "/root/.gemini/config/mcp_config.json"); ok {
				raw, err := os.ReadFile(m.HostPath)
				if err != nil {
					t.Errorf("read mounted mcp_config.json: %v", err)
					return
				}
				seenMCP = string(raw)
			}
		},
	}
	srv := newQuestionServer(t, stateDir, agent, gh, r)

	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("first sweep started no run")
	}

	req := r.runs()[0]
	if tool, ok := mountAt(req, question.ToolBinary); !ok || tool.HostPath != "/opt/hl-agents/bin/hl-agentd" {
		t.Errorf("tool binary mount = %+v (ok=%v)", tool, ok)
	}
	if req.Close == nil {
		t.Error("Close channel is nil, want host-side close on question")
	}
	if !strings.Contains(seenMCP, `"hl-agents"`) || !strings.Contains(seenMCP, question.ToolBinary) {
		t.Errorf("mounted mcp_config.json = %q", seenMCP)
	}
	if len(req.Command) != 6 || req.Command[0] != "agy" || req.Command[1] != "-p" ||
		!strings.HasPrefix(req.Command[2], "Work on #42.") ||
		!strings.HasSuffix(req.Command[2], "\n\n"+question.Instructions) ||
		req.Command[3] != "--dangerously-skip-permissions" ||
		req.Command[4] != "--settings" || !strings.Contains(req.Command[5], "mcp(hl-agents/ask_question)") {
		t.Errorf("command = %q", req.Command)
	}
	posts, _ := gh.snapshot()
	if len(posts) != 1 || !strings.Contains(posts[0], "1. Mount the config folder read-only") {
		t.Fatalf("posts = %q", posts)
	}

	// Replying with /answer records the decision and resumes on the next sweep.
	r.write = nil
	gh.comment("octocat", "OWNER", "/answer 2")
	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("sweep after /answer started no run")
	}
	if _, body := gh.snapshot(); !strings.Contains(body, "Option 2: Bake it into the images") {
		t.Errorf("issue body missing recorded decision:\n%s", body)
	}
}

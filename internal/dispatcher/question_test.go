package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

const (
	qRepo  = "example/app"
	qIssue = 42

	qIssuesPath   = "/repos/" + qRepo + "/issues/"
	qIssuePath    = qIssuesPath + "42"
	qCommentsPath = qIssuePath + "/comments"
)

// newQuestionGitHub returns a fake GitHub with the open issue qRepo#qIssue.
// The test fails if anything asks for another issue.
func newQuestionGitHub(t *testing.T) *githubtest.GitHub {
	t.Helper()
	gh := githubtest.New(t, qRepo, "")
	gh.AddIssue(githubtest.Issue{
		Number: qIssue,
		Title:  "Add a flag",
		Body:   "Add a flag.\n\n<details>\n<summary>Notes</summary>\n\nhidden\n</details>\n",
		Labels: []string{"agent"},
	})
	t.Cleanup(func() {
		for _, r := range questionRequests(gh) {
			if r.Path != qIssuePath && r.Path != qCommentsPath && !strings.HasPrefix(r.Path, qIssuesPath+"comments/") {
				t.Errorf("request for another issue: %s %s", r.Method, r.Path)
			}
		}
	})
	return gh
}

// questionRequests returns the requests for a single issue or comment, which
// only questions send. The trigger sends lists.
func questionRequests(gh *githubtest.GitHub) []githubtest.Request {
	return slices.DeleteFunc(gh.Requests(), func(r githubtest.Request) bool { return !strings.HasPrefix(r.Path, qIssuesPath) })
}

// questionPosts returns the comments that hl-agentd posted on qIssue.
func questionPosts(gh *githubtest.GitHub) []string {
	var posts []string
	for _, c := range gh.Comments(qIssue) {
		if c.Author == githubtest.BotLogin {
			posts = append(posts, c.Body)
		}
	}
	return posts
}

// comment has someone comment on qIssue now.
func comment(gh *githubtest.GitHub, author, assoc, body string) {
	gh.AddComment(qIssue, githubtest.Comment{
		Author:            author,
		AuthorType:        "User",
		AuthorAssociation: assoc,
		Body:              body,
		CreatedAt:         time.Now().UTC().Truncate(time.Second),
	})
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
	if m, ok := mountAt(req, askquestion.GuestDir); ok {
		switch {
		case write != nil:
			if err := write(m.HostPath); err != nil {
				return runner.RunResult{}, err
			}
		case ask != "":
			raw, err := json.Marshal(askquestion.Draft{Question: ask, Options: []string{"Yes", "No"}, Recommendation: 1})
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
		case <-time.After(time.Hour):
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

func questionAgent() fleet.Agent {
	return fleet.Agent{
		CLIs:             []fleet.CLI{{Image: "ghcr.io/example/agent:latest"}},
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
func newQuestionServer(t *testing.T, stateDir string, agent fleet.Agent, gh *githubtest.GitHub, r runner.Runner) *Server {
	t.Helper()
	store, err := githubissues.OpenQuestions(QuestionsFile(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, stateDir, "worker", agent)
	s.Runner = r
	s.GitHubAuth = identMinter{}
	s.Questions = store
	s.ToolBinary = "/opt/hl-agents/bin/hl-agentd"
	useGitHub(s, gh)
	s.questionPoll = time.Hour
	return s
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
	gh := newQuestionGitHub(t)
	r := &askRunner{ask: "Should the flag be --foo or --bar? cc @admin <!-- hidden -->\n"}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)

	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("first sweep started no run")
	}

	// The question is posted on the run's issue, sanitized, with the
	// questionIdentity token, which the microVM never gets.
	posts := questionPosts(gh)
	if len(posts) != 1 {
		t.Fatalf("posts = %q, want one", posts)
	}
	if !strings.Contains(posts[0], "--foo or --bar? cc @\u200badmin &lt;!-- hidden -->") {
		t.Errorf("question not sanitized:\n%s", posts[0])
	}
	if len(questionRequests(gh)) == 0 {
		t.Error("no GitHub requests for the question")
	}
	for _, r := range questionRequests(gh) {
		if r.Token != "tok-asker" {
			t.Errorf("%s %s used token %q, want tok-asker", r.Method, r.Path, r.Token)
		}
	}
	req := r.runs()[0]
	if req.ExtraEnv["GH_TOKEN"] != "tok-runner" {
		t.Errorf("guest GH_TOKEN = %q", req.ExtraEnv["GH_TOKEN"])
	}
	if strings.Contains(fmt.Sprint(req), "tok-asker") {
		t.Error("the run request carries the questionIdentity token")
	}
	qMount, ok := mountAt(req, askquestion.GuestDir)
	if !ok {
		t.Fatal("no question folder mounted")
	}
	// The agent asks with the tool hl-agentd's binary serves in the guest,
	// and learns when to ask from its system prompt, not its prompt.
	if bin, ok := mountAt(req, tool.Binary); !ok || bin.HostPath != "/opt/hl-agents/bin/hl-agentd" || !bin.ReadOnly || bin.Relabel != runner.RelabelNone {
		t.Errorf("tool binary mount = %+v (ok=%v)", bin, ok)
	}
	if n := len(req.Command); n < 3 || !strings.HasPrefix(req.Command[n-3], "--mcp-config=") ||
		req.Command[n-2] != "--append-system-prompt" || req.Command[n-1] != askquestion.Instructions {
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
	if posts := questionPosts(gh); len(posts) != 1 {
		t.Fatalf("posts after restart = %d, want 1", len(posts))
	}

	// Answers that don't count.
	comment(gh, "stranger", "NONE", "/answer use --evil")
	comment(gh, "contrib", "CONTRIBUTOR", "/answer use --evil")
	comment(gh, "owner", "OWNER", "I'd say /answer --evil")
	if rec := reconcileOnce(t, srv); rec != nil {
		t.Fatalf("an answer that doesn't count started %+v", rec)
	}

	// An answer from a collaborator is recorded in the visible part of the
	// body and starts a fresh run that sees it.
	comment(gh, "octocat", "COLLABORATOR", "/answer option 1: --foo")
	rec := reconcileOnce(t, srv)
	if rec == nil {
		t.Fatal("the answer started no run")
	}
	body := gh.Issue(qIssue).Body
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
	gh := newQuestionGitHub(t)
	agent := questionAgent()
	agent.DailyCap = 1
	r := &askRunner{ask: "Which flag?"}
	srv := newQuestionServer(t, stateDir, agent, gh, r)
	reconcileOnce(t, srv)

	comment(gh, "octocat", "OWNER", "/answer --foo")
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
	body := gh.Issue(qIssue).Body
	if strings.Count(body, "> --foo") != 1 {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionAnswerRecordedOnce(t *testing.T) {
	// A sweep that updated the body and stopped before it dropped the
	// question doesn't record the answer twice.
	stateDir := t.TempDir()
	gh := newQuestionGitHub(t)
	r := &askRunner{ask: "Which flag?"}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)
	reconcileOnce(t, srv)
	q, _ := srv.Questions.Get(qRepo, qIssue)
	comment(gh, "octocat", "OWNER", "/answer --foo")

	r.ask = ""
	reconcileOnce(t, srv)
	if err := srv.Questions.Update(q); err != nil {
		t.Fatal(err)
	}
	reconcileOnce(t, srv)
	if body := gh.Issue(qIssue).Body; strings.Count(body, "> --foo") != 1 {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionFailedPost(t *testing.T) {
	t.Run("retried at the next sweep", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: qCommentsPath, Times: 1})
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
		if posts := questionPosts(gh); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1", len(posts))
		}
		if q, _ := srv.Questions.Get(qRepo, qIssue); !q.Posted() || q.Text != "" {
			t.Fatalf("question after retry = %+v", q)
		}
	})

	t.Run("posted despite the error", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: qCommentsPath, Times: 1, AfterEffect: true})
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		reconcileOnce(t, srv)
		r.ask = ""
		reconcileOnce(t, srv)
		if posts := questionPosts(gh); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1: the comment was posted twice", len(posts))
		}
		if q, _ := srv.Questions.Get(qRepo, qIssue); !q.Posted() {
			t.Fatalf("question not adopted: %+v", q)
		}
	})

	t.Run("dropped after repeated failures", func(t *testing.T) {
		const maxFailedPosts = 3
		gh := newQuestionGitHub(t)
		gh.Fail(githubtest.Failure{Method: http.MethodPost, Path: qCommentsPath, Times: maxFailedPosts})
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
	for name, change := range map[string]func(gh *githubtest.GitHub, id int64){
		"issue closed": func(gh *githubtest.GitHub, _ int64) {
			issue := gh.Issue(qIssue)
			issue.State = "closed"
			gh.AddIssue(issue)
		},
		"comment deleted": func(gh *githubtest.GitHub, id int64) { gh.DeleteComment(id) },
	} {
		t.Run(name, func(t *testing.T) {
			gh := newQuestionGitHub(t)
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
			if body := gh.Issue(qIssue).Body; strings.Contains(body, "Decisions") {
				t.Errorf("body changed:\n%s", body)
			}
		})
	}
}

func TestQuestionEdited(t *testing.T) {
	// Someone removed a private detail from the question: the decision
	// copies the question as it reads now.
	gh := newQuestionGitHub(t)
	r := &askRunner{ask: "Use the key sk-secret or a new one?"}
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
	reconcileOnce(t, srv)
	q, _ := srv.Questions.Get(qRepo, qIssue)
	posts := questionPosts(gh)
	gh.EditComment(q.CommentID, strings.Replace(posts[0], "sk-secret", "[redacted]", 1))
	comment(gh, "octocat", "OWNER", "/answer a new one")
	r.ask = ""
	reconcileOnce(t, srv)
	body := gh.Issue(qIssue).Body
	if strings.Contains(body, "sk-secret") || !strings.Contains(body, "> Use the key [redacted] or a new one?") {
		t.Errorf("issue body =\n%s", body)
	}
}

func TestQuestionAskedWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := newQuestionGitHub(t)
		wait := make(chan struct{})
		r := &askRunner{ask: "Which flag?", wait: wait}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		done := make(chan struct{})
		go func() {
			defer close(done)
			reconcileOnce(t, srv)
		}()
		time.Sleep(srv.questionPoll)
		synctest.Wait()
		if len(questionPosts(gh)) == 0 {
			t.Error("question not posted while the run was going")
		}
		close(wait)
		<-done
		if posts := questionPosts(gh); len(posts) != 1 {
			t.Fatalf("posts = %d, want 1", len(posts))
		}
	})
}

// TestQuestionEndsRun checks that a run that asked its question succeeds:
// an interactive session is closed once the question is posted, without
// waiting for its time limit, and an exit code doesn't make it fail.
func TestQuestionEndsRun(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gh := newQuestionGitHub(t)
			r := &askRunner{ask: "Which flag?", interactive: true}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			srv.questionPoll = defaultQuestionPoll
			rec := reconcileOnce(t, srv)
			if rec == nil || rec.Status != "succeeded" || rec.Error != "" {
				t.Fatalf("run = %+v, want succeeded", rec)
			}
			if posts := questionPosts(gh); len(posts) != 1 {
				t.Fatalf("posts = %d, want 1", len(posts))
			}
		})
	})

	t.Run("exit code", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		r := &askRunner{ask: "Which flag?", exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "succeeded" {
			t.Fatalf("run = %+v, want succeeded", rec)
		}
	})

	t.Run("no question", func(t *testing.T) {
		r := &askRunner{exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), newQuestionGitHub(t), r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "failed" {
			t.Fatalf("run = %+v, want failed", rec)
		}
	})

	t.Run("question refused", func(t *testing.T) {
		r := &askRunner{ask: "Is tok-runner the right token?", exitCode: 1}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), newQuestionGitHub(t), r)
		if rec := reconcileOnce(t, srv); rec == nil || rec.Status != "failed" {
			t.Fatalf("run = %+v, want failed", rec)
		}
	})
}

func TestQuestionRefused(t *testing.T) {
	for name, ask := range map[string]string{
		"too large":    strings.Repeat("a", askquestion.MaxSize+1),
		"guest token":  "Is tok-runner the right token?",
		"only spaces":  " \n\t",
		"only control": "\x00\x01",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newQuestionGitHub(t)
			r := &askRunner{ask: ask}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			if posts := questionPosts(gh); len(posts) != 0 {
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
			gh := newQuestionGitHub(t)
			r := &askRunner{ask: "Which flag?"}
			srv := newQuestionServer(t, t.TempDir(), agent, gh, r)
			if edit == nil {
				srv.ToolBinary = ""
			}
			reconcileOnce(t, srv)
			runs := r.runs()
			_, hasQ := mountAt(runs[0], askquestion.GuestDir)
			_, hasTool := mountAt(runs[0], tool.Binary)
			if len(runs) != 1 || hasQ || hasTool ||
				slices.Contains(runs[0].Command, "--append-system-prompt") || slices.ContainsFunc(runs[0].Command, isMCPConfig) {
				t.Fatalf("runs = %+v, want one without a question folder, tool or instructions", runs)
			}
			if posts := questionPosts(gh); len(posts) != 0 || len(questionRequests(gh)) != 0 {
				t.Fatalf("GitHub used: posts %q, requests %v", posts, questionRequests(gh))
			}
		})
	}

	t.Run("runs started by hand", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		r := &askRunner{ask: "Which flag?"}
		srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
		if _, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "worker", Label: "issue-42"}); err != nil {
			t.Fatal(err)
		}
		runs := r.runs()
		_, hasQ := mountAt(runs[0], askquestion.GuestDir)
		_, hasTool := mountAt(runs[0], tool.Binary)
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
		return os.WriteFile(filepath.Join(dir, askquestion.JSONFileName), []byte(content), 0o644)
	}
}

const optionsJSON = `{
	"question": "How should the config be shared with @admin's guest?",
	"options": ["Mount the config folder read-only", "Bake it into the images", "Fetch it at startup"],
	"recommendation": 2
}`

func TestQuestionWithOptions(t *testing.T) {
	stateDir := t.TempDir()
	gh := newQuestionGitHub(t)
	r := &askRunner{write: writeJSON(optionsJSON)}
	srv := newQuestionServer(t, stateDir, questionAgent(), gh, r)
	reconcileOnce(t, srv)

	posts := questionPosts(gh)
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
	comment(gh, "octocat", "OWNER", "/answer 2 keep it small")
	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("the answer started no run")
	}
	body := gh.Issue(qIssue).Body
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
			gh := newQuestionGitHub(t)
			r := &askRunner{write: writeJSON(optionsJSON)}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			r.write = nil
			comment(gh, "octocat", "OWNER", answer)
			reconcileOnce(t, srv)
			if body := gh.Issue(qIssue).Body; !strings.Contains(body, want) {
				t.Errorf("issue body doesn't have %q:\n%s", want, body)
			}
		})
	}
}

func TestQuestionPostedAtFirstValidRead(t *testing.T) {
	gh := newQuestionGitHub(t)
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
		if posts := questionPosts(gh); len(posts) != step.posts {
			t.Fatalf("posts after reading %q = %d, want %d", step.content, len(posts), step.posts)
		}
	}
}

func TestQuestionMarkdownFileIgnored(t *testing.T) {
	gh := newQuestionGitHub(t)
	r := &askRunner{write: func(dir string) error {
		return os.WriteFile(filepath.Join(dir, "question.md"), []byte("Which flag?"), 0o644)
	}}
	srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
	reconcileOnce(t, srv)
	if posts := questionPosts(gh); len(posts) != 0 {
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
	start := func(t *testing.T, gh *githubtest.GitHub, fields string) *Server {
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
	answer := func(t *testing.T, gh *githubtest.GitHub, srv *Server) {
		t.Helper()
		comment(gh, "octocat", "OWNER", "/answer 2 flags")
		if rec := reconcileOnce(t, srv); rec == nil {
			t.Fatal("the answer started no run")
		}
		body := gh.Issue(qIssue).Body
		for _, want := range []string{"> Which flag?\n", "> 2 flags\n"} {
			if !strings.Contains(body, want) {
				t.Errorf("issue body doesn't have %q:\n%s", want, body)
			}
		}
	}

	t.Run("not posted", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		srv := start(t, gh, `"text": "Which flag?"`)
		if rec := reconcileOnce(t, srv); rec != nil {
			t.Fatalf("sweep with an open question started %+v", rec)
		}
		posts := questionPosts(gh)
		if len(posts) != 1 || !strings.Contains(posts[0], "\n\nWhich flag?\n\n") || strings.Contains(posts[0], "/answer <number>") {
			t.Fatalf("posts = %q, want one with the question and no options", posts)
		}
		answer(t, gh, srv)
	})

	t.Run("posted", func(t *testing.T) {
		gh := newQuestionGitHub(t)
		gh.AddComment(qIssue, githubtest.Comment{
			Author:            githubtest.BotLogin,
			AuthorType:        "Bot",
			AuthorAssociation: "NONE",
			Body:              githubissues.CommentBody(githubissues.Question{Agent: "worker", Nonce: "n1", Text: "Which flag?"}),
			CreatedAt:         time.Now().UTC().Truncate(time.Second),
		})
		c := gh.Comments(qIssue)[0]
		url := fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", qRepo, qIssue, c.ID)
		srv := start(t, gh, fmt.Sprintf(`"commentId": %d, "commentUrl": %q, "postedAt": %q`, c.ID, url, c.CreatedAt.Format(time.RFC3339Nano)))
		answer(t, gh, srv)
		if posts := questionPosts(gh); len(posts) != 1 {
			t.Errorf("posts = %q, want only the first: the question was posted already", posts)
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
			return os.Symlink(secret, filepath.Join(dir, askquestion.JSONFileName))
		},
	} {
		t.Run(name, func(t *testing.T) {
			gh := newQuestionGitHub(t)
			r := &askRunner{write: write}
			srv := newQuestionServer(t, t.TempDir(), questionAgent(), gh, r)
			reconcileOnce(t, srv)
			if posts := questionPosts(gh); len(posts) != 0 {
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
	gh := newQuestionGitHub(t)
	agent := questionAgent()
	agent.CLIs[0].CLI = "agy"
	agent.CLIs[0].Command = []string{"agy", "-p"}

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
	if bin, ok := mountAt(req, tool.Binary); !ok || bin.HostPath != "/opt/hl-agents/bin/hl-agentd" {
		t.Errorf("tool binary mount = %+v (ok=%v)", bin, ok)
	}
	if req.Close == nil {
		t.Error("Close channel is nil, want host-side close on question")
	}
	if !strings.Contains(seenMCP, `"hl-agents"`) || !strings.Contains(seenMCP, tool.Binary) || !strings.Contains(seenMCP, `["mcp","ask_question"]`) {
		t.Errorf("mounted mcp_config.json = %q", seenMCP)
	}
	if len(req.Command) != 6 || req.Command[0] != "agy" || req.Command[1] != "-p" ||
		!strings.HasPrefix(req.Command[2], "Work on #42.") ||
		!strings.HasSuffix(req.Command[2], "\n\n"+askquestion.Instructions) ||
		req.Command[3] != "--dangerously-skip-permissions" ||
		req.Command[4] != "--settings" || !strings.Contains(req.Command[5], "mcp(hl-agents/ask_question)") {
		t.Errorf("command = %q", req.Command)
	}
	posts := questionPosts(gh)
	if len(posts) != 1 || !strings.Contains(posts[0], "1. Mount the config folder read-only") {
		t.Fatalf("posts = %q", posts)
	}

	// Replying with /answer records the decision and resumes on the next sweep.
	r.write = nil
	comment(gh, "octocat", "OWNER", "/answer 2")
	if rec := reconcileOnce(t, srv); rec == nil {
		t.Fatal("sweep after /answer started no run")
	}
	if body := gh.Issue(qIssue).Body; !strings.Contains(body, "Option 2: Bake it into the images") {
		t.Errorf("issue body missing recorded decision:\n%s", body)
	}
}

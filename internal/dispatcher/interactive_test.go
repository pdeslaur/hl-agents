package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/worktree"
)

// terminalRunner keeps each run's session open until exit is called, like a person working in it.
type terminalRunner struct {
	mu   sync.Mutex
	reqs []runner.RunRequest
	open map[string]chan struct{}
	// fail, when set, is returned without opening a session.
	fail error
}

func (r *terminalRunner) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	if r.fail != nil {
		defer r.mu.Unlock()
		return runner.RunResult{}, r.fail
	}
	id := "session:" + string(rune('0'+len(r.reqs)))
	done := make(chan struct{})
	if r.open == nil {
		r.open = map[string]chan struct{}{}
	}
	r.open[id] = done
	r.mu.Unlock()
	req.OnStart(runner.Tab{SessionID: id, BlockID: "block:1"})
	<-done
	return runner.RunResult{SessionID: id, BlockID: "block:1"}, nil
}

func (r *terminalRunner) sessionOpen(_ context.Context, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.open[id] != nil, nil
}

func (r *terminalRunner) exit(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.open[id])
	delete(r.open, id)
}

func (r *terminalRunner) last() runner.RunRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[len(r.reqs)-1]
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func newInteractiveServer(t *testing.T, r *terminalRunner) *Server {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "remote", "example", "app.git")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	claude := testAgent()
	claude.CLIs[0].Command = nil
	claude.Repos = []string{"example/app", "example/api"}
	claude.TTL = "4h"
	claude.KeepOpen = "10m"
	printing := testAgent()
	printing.CLIs[0].Command = []string{"-p"}
	agy := testAgent()
	agy.CLIs[0].Command = []string{"agy", "-p"}
	agy.CLIs[0].CLI = "agy"
	s := newTestServer(t, filepath.Join(dir, "state"), "claude", claude)
	agyTerminal := testAgent()
	agyTerminal.CLIs[0].Command = []string{"agy"}
	agyTerminal.CLIs[0].CLI = "agy"
	agyTerminal.CLIs[0].TranscriptPath = ""
	agyPrompt := testAgent()
	agyPrompt.CLIs[0].Command = []string{"agy", "--prompt"}
	agyPrompt.CLIs[0].CLI = "agy"
	s.Config.Agents["agy-terminal"] = agyTerminal
	s.Config.Agents["agy-prompt"] = agyPrompt
	s.Config.Agents["print"] = printing
	s.Config.Agents["agy"] = agy
	s.Runner = r
	s.SessionOpen = r.sessionOpen
	s.Worktrees = &worktree.Manager{Root: s.Config.WorkDir, BaseURL: filepath.Join(dir, "remote")}
	return s
}

// waitEnded waits until every goroutine is blocked, without moving the clock, and fails if agent still has a run.
func waitEnded(t *testing.T, s *Server, agent string) {
	t.Helper()
	synctest.Wait()
	if s.runs.isRunning(agent) {
		t.Fatal("run didn't end")
	}
}

func TestInteractiveResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &terminalRunner{}
		s := newInteractiveServer(t, r)
		ctx := t.Context()

		rec, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Repo: "app", Label: "fix"})
		if err != nil {
			t.Fatal(err)
		}
		if rec.Status != "running" || rec.SessionID != "session:1" || rec.Repo != "example/app" {
			t.Errorf("record = %+v", rec)
		}
		first := r.last()
		if first.FinishDir != "" || first.KeepOpen != 0 || first.TTL != 4*time.Hour {
			t.Errorf("finish %q, keepOpen %v, ttl %v", first.FinishDir, first.KeepOpen, first.TTL)
		}

		// Still open: resuming goes back to it.
		again, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Resume: "fix"})
		if err != nil || again.SessionID != "session:1" || len(r.reqs) != 1 {
			t.Fatalf("resume while open = %+v, %v, %d runs", again, err, len(r.reqs))
		}

		draft := filepath.Join(first.WorkDir, "draft.txt")
		if err := os.WriteFile(draft, []byte("wip"), 0o644); err != nil {
			t.Fatal(err)
		}
		firstTr, ok := mountAt(first, "/root/.claude/projects")
		if !ok {
			t.Fatalf("first run missing transcript mount: %+v", first.Mounts)
		}
		chat := filepath.Join(firstTr.HostPath, "-work")
		if err := os.Mkdir(chat, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(chat, "1.jsonl"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.exit("session:1")
		waitEnded(t, s, "claude")

		// A run by hand must not replace the clone.
		if _, err := s.Dispatch(ctx, DispatchRequest{Agent: "claude", Repo: "example/app", Label: "fix"}); !errors.Is(err, errInvalidRequest) {
			t.Errorf("run with the session's label = %v, want errInvalidRequest", err)
		}

		back, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Resume: "fix"})
		if err != nil {
			t.Fatal(err)
		}
		second := r.last()
		secondTr, ok := mountAt(second, "/root/.claude/projects")
		if !ok || back.SessionID != "session:2" || second.WorkDir != first.WorkDir || secondTr.HostPath != firstTr.HostPath {
			t.Errorf("resumed %+v in %s with %+v", back, second.WorkDir, secondTr)
		}
		if second.ContainerName == first.ContainerName {
			t.Errorf("both runs have container %s", first.ContainerName)
		}
		if !slices.Contains(second.Command, "--continue") || slices.Contains(first.Command, "--continue") {
			t.Errorf("commands = %v, then %v", first.Command, second.Command)
		}
		if b, err := os.ReadFile(draft); err != nil || string(b) != "wip" {
			t.Errorf("draft = %q, %v", b, err)
		}
		r.exit("session:2")
		waitEnded(t, s, "claude")
	})
}

const (
	agyBrain         = "/root/.gemini/antigravity-cli/brain"
	agyConversations = "/root/.gemini/antigravity-cli/conversations"
)

func TestInteractiveResumeAgy(t *testing.T) {
	for _, tc := range []struct {
		name string
		// firstPath and nextPath are the agent's transcriptPath in each run.
		firstPath, nextPath string
		// writes is the guest folder that the first run leaves a file in.
		writes    string
		continues bool
	}{
		{name: "conversation", writes: agyConversations, continues: true},
		{name: "only brain", writes: agyBrain},
		{name: "transcriptPath is the folder", firstPath: agyConversations + "/", nextPath: agyConversations + "/", writes: agyConversations, continues: true},
		{name: "transcriptPath becomes the folder", nextPath: agyConversations, writes: agyConversations, continues: true},
		{name: "transcriptPath was the folder", firstPath: agyConversations, writes: agyConversations, continues: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &terminalRunner{}
				s := newInteractiveServer(t, r)
				// at finds the only mount at guest, however the path is written.
				at := func(req runner.RunRequest, guest string) runner.Mount {
					t.Helper()
					var found []runner.Mount
					for _, m := range req.Mounts {
						if filepath.Clean(m.GuestPath) == guest {
							found = append(found, m)
						}
					}
					if len(found) != 1 || found[0].ReadOnly || found[0].Relabel != runner.RelabelPrivate {
						t.Fatalf("mounts at %s = %+v, want one private and writable", guest, found)
					}
					return found[0]
				}
				s.Config.Agents["agy-terminal"].CLIs[0].TranscriptPath = tc.firstPath
				if _, err := s.DispatchInteractive(t.Context(), InteractiveRequest{Agent: "agy-terminal", Label: "fix"}); err != nil {
					t.Fatal(err)
				}
				first := r.last()
				if want := []string{"agy", "--dangerously-skip-permissions"}; !slices.Equal(first.Command, want) {
					t.Errorf("first command = %q, want %q", first.Command, want)
				}
				conversations := at(first, agyConversations).HostPath
				if err := os.WriteFile(filepath.Join(at(first, tc.writes).HostPath, "1.db"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				// The guest can change its folder's mode.
				if err := os.Chmod(conversations, 0o777); err != nil {
					t.Fatal(err)
				}
				r.exit("session:1")
				waitEnded(t, s, "agy-terminal")
				if st, err := os.Stat(conversations); err != nil || st.Mode().Perm() != 0o700 {
					t.Errorf("conversations folder after the run = %v, %v, want mode 0700", st, err)
				}

				s.Config.Agents["agy-terminal"].CLIs[0].TranscriptPath = tc.nextPath
				if _, err := s.DispatchInteractive(t.Context(), InteractiveRequest{Agent: "agy-terminal", Resume: "fix"}); err != nil {
					t.Fatal(err)
				}
				second := r.last()
				if got := at(second, agyConversations).HostPath; got != conversations {
					t.Errorf("resumed with conversations in %s, want %s", got, conversations)
				}
				if got := slices.Contains(second.Command, "--continue"); got != tc.continues {
					t.Errorf("resumed with %q, want --continue: %v", second.Command, tc.continues)
				}
				r.exit("session:2")
				waitEnded(t, s, "agy-terminal")
			})
		})
	}
}

func TestPruneConversations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &terminalRunner{}
		s := newInteractiveServer(t, r)
		ctx := t.Context()
		if _, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "agy-terminal", Label: "fix"}); err != nil {
			t.Fatal(err)
		}
		m, ok := mountAt(r.last(), agyConversations)
		if !ok {
			t.Fatalf("no conversations mount in %+v", r.last().Mounts)
		}
		prune := func() (kept bool) {
			s.PruneInteractive(ctx)
			s.PruneTranscripts(ctx, time.Now())
			_, err := os.Stat(m.HostPath)
			return err == nil
		}
		time.Sleep(2 * interactiveRetention)
		if !prune() {
			t.Error("conversations deleted while the session is open")
		}
		r.exit("session:1")
		waitEnded(t, s, "agy-terminal")
		time.Sleep(interactiveRetention)
		if !prune() {
			t.Error("conversations deleted while the session can be resumed")
		}
		time.Sleep(time.Second)
		if prune() {
			t.Error("conversations kept after the session was deleted")
		}
	})
}

func TestInteractiveResumeAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &terminalRunner{}
		s := newInteractiveServer(t, r)
		if _, err := s.DispatchInteractive(t.Context(), InteractiveRequest{Agent: "claude", Repo: "app", Label: "fix"}); err != nil {
			t.Fatal(err)
		}
		restarted := newTestServer(t, s.Config.StateDir, "claude", s.Config.Agents["claude"])
		restarted.Runner = r
		restarted.SessionOpen = r.sessionOpen
		restarted.Worktrees = &worktree.Manager{Root: s.Config.WorkDir}
		rec, err := restarted.DispatchInteractive(t.Context(), InteractiveRequest{Agent: "claude", Resume: "fix"})
		if err != nil || rec.SessionID != "session:1" || rec.Status != "running" || len(r.reqs) != 1 {
			t.Errorf("resume = %+v, %v, %d runs", rec, err, len(r.reqs))
		}
		r.exit("session:1")
		waitEnded(t, s, "claude")
	})
}

func TestInteractiveNotStarted(t *testing.T) {
	r := &terminalRunner{fail: errors.Join(runner.ErrNotStarted, errors.New("no rex"))}
	s := newInteractiveServer(t, r)
	rec, err := s.DispatchInteractive(t.Context(), InteractiveRequest{Agent: "claude", Repo: "app", Label: "fix"})
	if err != nil || rec.Status != "failed" || !strings.Contains(rec.Error, "no rex") {
		t.Errorf("run = %+v, %v", rec, err)
	}
	if got := s.listInteractive(t.Context()); len(got) != 0 {
		t.Errorf("sessions = %+v, want none", got)
	}
	if _, err := os.Stat(filepath.Join(s.Config.WorkDir, "claude", "fix")); !os.IsNotExist(err) {
		t.Errorf("clone is still there: %v", err)
	}
}

func TestInteractiveRefused(t *testing.T) {
	r := &terminalRunner{}
	s := newInteractiveServer(t, r)
	if err := s.saveInteractive(&interactiveSession{Agent: "claude", Label: "old", Repo: "example/app"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"agent":"claude"}`, 400, "choose a repo: example/app, example/api"},
		{`{"agent":"claude","repo":"web"}`, 400, "not allowed"},
		{`{"agent":"claude","repo":"app","label":"../x"}`, 400, "can only have"},
		{`{"agent":"claude","repo":"app","label":"old"}`, 400, "resume it"},
		{`{"agent":"claude","resume":"nope"}`, 400, "it has old"},
		{`{"agent":"claude","resume":"old","repo":"app"}`, 400, "keeps the session's repo"},
		{`{"agent":"print"}`, 400, "isn't interactive"},
		{`{"agent":"agy"}`, 400, "its command has -p"},
		{`{"agent":"agy-prompt"}`, 400, "can only have --prompt"},
		{`{"agent":"nope"}`, 404, "nope"},
	} {
		w := httptest.NewRecorder()
		s.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/interactive", bytes.NewBufferString(tc.body)))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s = %d %s, want %d with %q", tc.body, w.Code, w.Body, tc.status, tc.want)
		}
	}
	if len(r.reqs) != 0 {
		t.Errorf("%d runs started", len(r.reqs))
	}
}

func TestInteractiveHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &terminalRunner{}
		s := newInteractiveServer(t, r)
		w := httptest.NewRecorder()
		s.Handler(t.Context()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/interactive", strings.NewReader(`{"agent":"claude","repo":"app"}`)))
		var rec RunRecord
		if err := json.Unmarshal(w.Body.Bytes(), &rec); err != nil || w.Code != 200 || rec.SessionID != "session:1" || !strings.HasPrefix(rec.Label, "claude-") {
			t.Errorf("response = %d %+v, %v", w.Code, rec, err)
		}
		r.exit("session:1")
		waitEnded(t, s, "claude")
	})
}

func TestPruneInteractive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &terminalRunner{}
		s := newInteractiveServer(t, r)
		ctx := t.Context()
		for _, label := range []string{"done", "open"} {
			if _, err := s.DispatchInteractive(ctx, InteractiveRequest{Agent: "claude", Repo: "app", Label: label}); err != nil {
				t.Fatal(err)
			}
		}
		r.exit("session:1")
		synctest.Wait()

		labels := func() []string {
			var out []string
			for _, is := range s.listInteractive(ctx) {
				out = append(out, is.Label)
			}
			slices.Sort(out)
			return out
		}
		time.Sleep(interactiveRetention)
		s.PruneInteractive(ctx)
		if got := labels(); !slices.Equal(got, []string{"done", "open"}) {
			t.Errorf("within the retention: %v", got)
		}
		time.Sleep(time.Second)
		s.PruneInteractive(ctx)
		if got := labels(); !slices.Equal(got, []string{"open"}) {
			t.Errorf("after the retention: %v, want [open]", got)
		}
		if _, err := os.Stat(filepath.Join(s.Config.WorkDir, "claude", "done")); !os.IsNotExist(err) {
			t.Errorf("clone is still there: %v", err)
		}
		r.exit("session:2")
		waitEnded(t, s, "claude")
	})
}

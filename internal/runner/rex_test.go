package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/finish"
)

func TestRexKrunRunner(t *testing.T) {
	var calls [][]string
	r := &RexKrunRunner{
		Exec: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(calls) == 1 {
				return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"window:1","block_ids":["block:xyz"]}]}`), 0, nil
			}
			return []byte(`{"exit_code":42}`), 42, errors.New("exit status 42")
		},
	}

	res, err := r.Run(context.Background(), RunRequest{
		Label:       "homelab-fix",
		Image:       "ghcr.io/pdeslaur/agent-claude:latest",
		Command:     []string{"claude"},
		WorkDir:     "/var/lib/hl-agents/worktrees/run-1",
		Network:     "hl-agents",
		ProxyURL:    "http://hl-agentd-proxy:3128",
		TTL:         15 * time.Minute,
		KeepOpen:    true,
		UsageDir:    "/var/lib/hl-agents/state/usage/claude",
		QuestionDir: "/var/lib/hl-agents/state/questions/runs/issue-1-123",
		FindingsDir: "/var/lib/hl-agents/state/findings/path-internal-123",
		ToolBinary:  "/var/lib/hl-agents/bin/hl-agentd",
		OAuth: &OAuthMount{
			HostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json",
			GuestPath: "/root/.claude/.credentials.json",
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.SessionID != "session:abc" || res.BlockID != "block:xyz" || res.ExitCode != 42 {
		t.Errorf("result = %+v", res)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}

	newCall := calls[0]
	for _, want := range []string{
		"--shell=none",
		"--keep-open",
		"--pull=newer",
		"/usr/bin/krun",
		"IS_SANDBOX=1",
		"hl-agents",
		"HTTP_PROXY=http://hl-agentd-proxy:3128",
		"http_proxy=http://hl-agentd-proxy:3128",
		"HTTPS_PROXY=http://hl-agentd-proxy:3128",
		"https_proxy=http://hl-agentd-proxy:3128",
		"/var/lib/hl-agents/oauth/claude/.credentials.json:/root/.claude/.credentials.json:ro,z",
		"/var/lib/hl-agents/worktrees/run-1:/work:Z",
		"/var/lib/hl-agents/state/usage/claude:/run/hl-agents/usage:z",
		"/var/lib/hl-agents/state/questions/runs/issue-1-123:/run/hl-agents/question:Z",
		"HL_AGENTS_QUESTION_FILE=/run/hl-agents/question/question.md",
		"/var/lib/hl-agents/state/findings/path-internal-123:/run/hl-agents/findings:Z",
		"HL_AGENTS_FINDINGS_FILE=/run/hl-agents/findings/findings.json",
		// Read-only and not relabeled, since every run shares the binary.
		"/var/lib/hl-agents/bin/hl-agentd:/run/hl-agents/bin/hl-agentd:ro",
		"ghcr.io/pdeslaur/agent-claude:latest",
		"claude",
	} {
		if !slices.Contains(newCall, want) {
			t.Errorf("rex new args missing %q: %v", want, newCall)
		}
	}

	if slices.Contains(newCall, "--entrypoint") {
		t.Errorf("rex new args unexpectedly set --entrypoint: %v", newCall)
	}

	waitCall := calls[1]
	wantWait := []string{"/usr/local/bin/rex", "wait", "--json", "--for", "15m0s", "block:xyz"}
	if !slices.Equal(waitCall, wantWait) {
		t.Errorf("wait call = %v, want %v", waitCall, wantWait)
	}
}

func TestRexKrunRunnerKillsSessionWhenNotKeepOpen(t *testing.T) {
	var calls [][]string
	r := &RexKrunRunner{
		Exec: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			calls = append(calls, append([]string{name}, args...))
			if args[0] == "new" {
				return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"window:1","block_ids":["block:xyz"]}]}`), 0, nil
			}
			return nil, 0, nil
		},
	}

	res, err := r.Run(context.Background(), RunRequest{
		Label: "usage-check",
		Image: "img",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 || res.Closed {
		t.Errorf("result = %+v, want exit 0 and not closed", res)
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3: %v", len(calls), calls)
	}
	wantKill := []string{"/usr/local/bin/rex", "kill", "session:abc"}
	if !slices.Equal(calls[2], wantKill) {
		t.Errorf("kill call = %v, want %v", calls[2], wantKill)
	}
}

func TestRexKrunRunnerKillErrorIgnored(t *testing.T) {
	r := &RexKrunRunner{
		Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			switch args[0] {
			case "new":
				return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"window:1","block_ids":["block:xyz"]}]}`), 0, nil
			case "wait":
				return []byte(`{"exit_code":0}`), 0, nil
			case "kill":
				return nil, 1, errors.New("no such session")
			default:
				return nil, 1, errors.New("unexpected call")
			}
		},
	}

	res, err := r.Run(context.Background(), RunRequest{
		Label: "usage-check",
		Image: "img",
	})
	if err != nil {
		t.Fatalf("Run: %v, want nil error when kill fails", err)
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", res.ExitCode)
	}
}

func TestRexKrunRunnerClearEntrypoint(t *testing.T) {
	var newCall []string
	r := &RexKrunRunner{
		Exec: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			if newCall == nil {
				newCall = append([]string{name}, args...)
				return []byte(`{"session_id":"s","initial_windows":[{"window_id":"w","block_ids":["b"]}]}`), 0, nil
			}
			return nil, 0, nil
		},
	}
	if _, err := r.Run(context.Background(), RunRequest{
		Label:           "usage-check",
		Image:           "ghcr.io/example/agent-agy:latest",
		ClearEntrypoint: true,
		Command:         []string{"sh", "-c", "agy usage --json"},
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	i := slices.Index(newCall, "--entrypoint")
	imgIdx := slices.Index(newCall, "ghcr.io/example/agent-agy:latest")
	if i < 0 || i+1 >= len(newCall) || newCall[i+1] != "" || i > imgIdx {
		t.Errorf("rex new args missing --entrypoint \"\" before image: %v", newCall)
	}
}

func TestRexKrunRunnerExtraEnvFile(t *testing.T) {
	const secret = "ghs_supersecrettoken"
	var calls [][]string
	var envPath, envContent string
	var envMode os.FileMode
	r := &RexKrunRunner{
		Exec: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(calls) == 1 {
				i := slices.Index(args, "--env-file")
				if i < 0 {
					t.Fatalf("missing --env-file: %v", args)
				}
				envPath = args[i+1]
				st, err := os.Stat(envPath)
				if err != nil {
					t.Fatalf("stat env file: %v", err)
				}
				envMode = st.Mode().Perm()
				b, _ := os.ReadFile(envPath)
				envContent = string(b)
				return []byte(`{"session_id":"s","initial_windows":[{"window_id":"w","block_ids":["b"]}]}`), 0, nil
			}
			return nil, 0, nil
		},
	}
	_, err := r.Run(context.Background(), RunRequest{
		Label:    "x",
		Image:    "img",
		ExtraEnv: map[string]string{"GH_TOKEN": secret, "FOO": "bar"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), secret) {
			t.Errorf("secret leaked in argv: %v", c)
		}
	}
	if envMode != 0o600 {
		t.Errorf("env file mode = %o, want 600", envMode)
	}
	if envContent != "FOO=bar\nGH_TOKEN="+secret+"\n" {
		t.Errorf("env file content = %q", envContent)
	}
	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Errorf("env file not removed: %v", err)
	}
}

func TestRexKrunRunnerEnvFileCleanedOnError(t *testing.T) {
	var envPath string
	r := &RexKrunRunner{
		Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			envPath = args[slices.Index(args, "--env-file")+1]
			return nil, 1, errors.New("boom")
		},
	}
	_, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", ExtraEnv: map[string]string{"A": "b"}})
	if err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Errorf("env file not removed: %v", err)
	}
}

func TestRexKrunRunnerNoEnvFileWhenEmpty(t *testing.T) {
	r := &RexKrunRunner{}
	if args := r.buildNewArgs(RunRequest{Label: "x", Image: "img"}, ""); slices.Contains(args, "--env-file") {
		t.Errorf("unexpected --env-file: %v", args)
	}
}

func TestRexKrunRunnerTranscriptsAndName(t *testing.T) {
	r := &RexKrunRunner{}
	args := r.buildNewArgs(RunRequest{
		Label:         "issue-18",
		Image:         "img",
		ContainerName: "hl-agents_issue-worker_issue-18_20261220T100000Z-00ab",
		Transcripts: &TranscriptMount{
			HostDir:   "/var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T100000Z-00ab",
			GuestPath: "/root/.claude/projects",
		},
	}, "")
	i := slices.Index(args, "--name")
	if i < 0 || args[i+1] != "hl-agents_issue-worker_issue-18_20261220T100000Z-00ab" {
		t.Errorf("missing --name: %v", args)
	}
	want := "/var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T100000Z-00ab:/root/.claude/projects:Z"
	if j := slices.Index(args, want); j < 1 || args[j-1] != "-v" {
		t.Errorf("missing transcript mount %q: %v", want, args)
	}
	if img := slices.Index(args, "img"); i > img {
		t.Errorf("--name after the image: %v", args)
	}
}

func TestRexKrunRunnerNoNameOrTranscriptsByDefault(t *testing.T) {
	args := (&RexKrunRunner{}).buildNewArgs(RunRequest{Label: "x", Image: "img"}, "")
	if slices.Contains(args, "--name") {
		t.Errorf("unexpected --name: %v", args)
	}
	for _, a := range args {
		if strings.Contains(a, ".claude/projects") {
			t.Errorf("unexpected transcript mount: %v", args)
		}
	}
}

func TestRexKrunRunnerRejectsBadTranscriptPaths(t *testing.T) {
	for _, m := range []TranscriptMount{
		{HostDir: "relative", GuestPath: "/root/.claude/projects"},
		{HostDir: "/a:/etc", GuestPath: "/root/.claude/projects"},
		{HostDir: "/a", GuestPath: "/root/x,ro"},
		{HostDir: "/a", GuestPath: "/"},
		{HostDir: "/a", GuestPath: "/root/../etc"},
	} {
		r := &RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatalf("ran with %+v", m)
			return nil, 0, nil
		}}
		if _, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", Transcripts: &m}); err == nil {
			t.Errorf("accepted %+v", m)
		}
	}
}

func TestRexKrunRunnerRejectsBadToolBinary(t *testing.T) {
	for _, p := range []string{"hl-agentd", "/opt/a:b/hl-agentd", "/opt/hl-agentd,rw"} {
		r := &RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatalf("ran with %q", p)
			return nil, 0, nil
		}}
		if _, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", ToolBinary: p}); !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(%q) = %v, want ErrNotStarted", p, err)
		}
	}
}

// fakeRex plays a Rex server for one session whose process only ends when
// the session is killed, or when exit is closed.
type fakeRex struct {
	mu     sync.Mutex
	calls  [][]string
	killed chan struct{}
	exit   chan struct{}
}

func newFakeRex() *fakeRex {
	return &fakeRex{killed: make(chan struct{}), exit: make(chan struct{})}
}

func (f *fakeRex) count(verb string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c[1] == verb {
			n++
		}
	}
	return n
}

func (f *fakeRex) exec(ctx context.Context, name string, args ...string) ([]byte, int, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{name}, args...))
	f.mu.Unlock()
	switch args[0] {
	case "new":
		return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"w","block_ids":["block:xyz"]}]}`), 0, nil
	case "wait":
		select {
		case <-f.killed:
			return nil, 1, errors.New("exit status 1")
		case <-f.exit:
			return []byte(`{"exit_code":0}`), 0, nil
		case <-ctx.Done():
			return nil, 1, ctx.Err()
		}
	case "kill":
		if args[1] != "session:abc" {
			return nil, 1, errors.New("no such session")
		}
		close(f.killed)
		return nil, 0, nil
	case "rm":
		return nil, 0, nil
	}
	return nil, 1, errors.New("unexpected call")
}

// fakeClock moves ahead by step each time it's read.
type fakeClock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(c.step)
	return c.t
}

func finishRun(t *testing.T, f *fakeRex, dir string) (RunResult, error) {
	t.Helper()
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0), step: 10 * time.Second}
	r := &RexKrunRunner{Exec: f.exec, Poll: time.Millisecond, Now: clock.now}
	return r.Run(context.Background(), RunRequest{Label: "x", Image: "img", FinishDir: dir, CloseAfter: 2 * time.Minute})
}

func writeFinished(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, finish.FileName), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRexKrunRunnerClosesFinishedSession(t *testing.T) {
	f := newFakeRex()
	dir := t.TempDir()
	writeFinished(t, dir)
	res, err := finishRun(t, f, dir)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Closed {
		t.Errorf("result = %+v, want closed", res)
	}
	if n := f.count("kill"); n != 1 {
		t.Errorf("kills = %d, want 1", n)
	}
	args := f.calls[0]
	want := dir + ":" + finish.GuestDir + ":Z"
	if i := slices.Index(args, want); i < 1 || args[i-1] != "-v" {
		t.Errorf("missing finish mount %q: %v", want, args)
	}
}

func TestRexKrunRunnerNeverClosesWorkingAgent(t *testing.T) {
	f := newFakeRex()
	go func() {
		for f.count("wait") == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		if f.count("kill") != 0 {
			t.Error("closed an agent that never finished")
		}
		close(f.exit)
	}()
	res, err := finishRun(t, f, t.TempDir())
	if err != nil || res.Closed || res.ExitCode != 0 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if n := f.count("kill"); n != 1 {
		t.Errorf("kills = %d, want 1 cleanup kill after wait: %v", n, f.calls)
	}
}

func TestRexKrunRunnerClosingOff(t *testing.T) {
	f := newFakeRex()
	dir := t.TempDir()
	writeFinished(t, dir)
	close(f.exit)
	r := &RexKrunRunner{Exec: f.exec, Poll: time.Millisecond}
	res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", FinishDir: dir, KeepOpen: true})
	if err != nil || res.Closed || f.count("kill") != 0 {
		t.Fatalf("Run = %+v, %v; closed with CloseAfter unset", res, err)
	}
}

// TestRexKrunRunnerClosesOnRequest closes the session as soon as Close is
// closed, even with no finish folder, and not before.
func TestRexKrunRunnerClosesOnRequest(t *testing.T) {
	f := newFakeRex()
	stop := make(chan struct{})
	go func() {
		for f.count("wait") == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if f.count("kill") != 0 {
			t.Error("closed before Close was closed")
		}
		close(stop)
	}()
	r := &RexKrunRunner{Exec: f.exec, Poll: time.Millisecond}
	res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", Close: stop})
	if err != nil || !res.Closed {
		t.Fatalf("Run = %+v, %v; want closed", res, err)
	}
	if n := f.count("kill"); n != 1 {
		t.Errorf("kills = %d, want 1", n)
	}
}

func TestRexKrunRunnerNotStarted(t *testing.T) {
	created := []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"window:1","block_ids":["block:xyz"]}]}`)
	exits := func(code int) ExecFunc {
		return func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			if args[0] == "new" {
				return created, 0, nil
			}
			if code == 0 {
				return nil, 0, nil
			}
			return nil, code, fmt.Errorf("exit status %d", code)
		}
	}
	for _, tc := range []struct {
		name  string
		exec  ExecFunc
		req   RunRequest
		start bool
	}{
		{name: "no image", exec: exits(0), req: RunRequest{Label: "x"}},
		{name: "rex new fails", exec: func(context.Context, string, ...string) ([]byte, int, error) {
			return nil, 1, errors.New("exit status 1")
		}, req: RunRequest{Label: "x", Image: "img"}},
		{name: "podman error", exec: exits(125), req: RunRequest{Label: "x", Image: "img"}},
		{name: "command can't be invoked", exec: exits(126), req: RunRequest{Label: "x", Image: "img"}},
		{name: "command not found", exec: exits(127), req: RunRequest{Label: "x", Image: "img"}},
		{name: "agent fails", exec: exits(1), req: RunRequest{Label: "x", Image: "img"}, start: true},
		{name: "agent succeeds", exec: exits(0), req: RunRequest{Label: "x", Image: "img"}, start: true},
		{name: "unreadable rex new output", exec: func(context.Context, string, ...string) ([]byte, int, error) {
			return []byte("not json"), 0, nil
		}, req: RunRequest{Label: "x", Image: "img"}, start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &RexKrunRunner{Exec: tc.exec}
			_, err := r.Run(context.Background(), tc.req)
			if got := errors.Is(err, ErrNotStarted); got == tc.start {
				t.Fatalf("errors.Is(%v, ErrNotStarted) = %v, want %v", err, got, !tc.start)
			}
		})
	}
}

func TestRexKrunRunnerCanceledRexNewMayHaveStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
		cancel()
		return nil, -1, context.Canceled
	}}
	_, err := r.Run(ctx, RunRequest{Label: "x", Image: "img"})
	if err == nil || errors.Is(err, ErrNotStarted) {
		t.Fatalf("err = %v, want an error that doesn't match ErrNotStarted", err)
	}
}

func TestRexKrunRunnerSkills(t *testing.T) {
	args := (&RexKrunRunner{}).buildNewArgs(RunRequest{
		Label: "x",
		Image: "img",
		Skills: []SkillMount{
			{HostDir: "/var/lib/hl-agents/state/skills/x-1/issue", GuestPath: "/root/.claude/skills/issue"},
			{HostDir: "/var/lib/hl-agents/state/skills/x-1/pr", GuestPath: "/root/.claude/skills/pr"},
		},
	}, "")
	img := slices.Index(args, "img")
	for _, want := range []string{
		"/var/lib/hl-agents/state/skills/x-1/issue:/root/.claude/skills/issue:ro,Z",
		"/var/lib/hl-agents/state/skills/x-1/pr:/root/.claude/skills/pr:ro,Z",
	} {
		if j := slices.Index(args, want); j < 1 || args[j-1] != "-v" || j > img {
			t.Errorf("missing read-only skill mount %q before the image: %v", want, args)
		}
	}

	for _, a := range (&RexKrunRunner{}).buildNewArgs(RunRequest{Label: "x", Image: "img"}, "") {
		if strings.Contains(a, "skills") {
			t.Errorf("unexpected skill mount without skills: %q", a)
		}
	}
}

func TestRexKrunRunnerRejectsBadSkillPaths(t *testing.T) {
	for _, m := range []SkillMount{
		{HostDir: "relative", GuestPath: "/root/.claude/skills/a"},
		{HostDir: "/state/skills/a", GuestPath: "/root/.claude/skills/../a"},
		{HostDir: "/state/skills/a,b", GuestPath: "/root/.claude/skills/a"},
	} {
		_, err := (&RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatal("rex called with a bad skill mount")
			return nil, 0, nil
		}}).Run(context.Background(), RunRequest{Label: "x", Image: "img", Skills: []SkillMount{m}})
		if !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(%+v) = %v, want ErrNotStarted", m, err)
		}
	}
}

func TestRexKrunRunnerFiles(t *testing.T) {
	args := (&RexKrunRunner{}).buildNewArgs(RunRequest{
		Label: "x",
		Image: "img",
		Files: []FileMount{
			{HostPath: "/var/lib/hl-agents/state/files/x-1/0", GuestPath: "/root/.gemini/antigravity-cli/mcp_config.json"},
			{HostPath: "/var/lib/hl-agents/state/files/x-1/1", GuestPath: "/etc/agent/extra.json"},
		},
	}, "")
	img := slices.Index(args, "img")
	for _, want := range []string{
		"/var/lib/hl-agents/state/files/x-1/0:/root/.gemini/antigravity-cli/mcp_config.json:ro,Z",
		"/var/lib/hl-agents/state/files/x-1/1:/etc/agent/extra.json:ro,Z",
	} {
		if j := slices.Index(args, want); j < 1 || args[j-1] != "-v" || j > img {
			t.Errorf("missing read-only file mount %q before the image: %v", want, args)
		}
	}

	for _, a := range (&RexKrunRunner{}).buildNewArgs(RunRequest{Label: "x", Image: "img"}, "") {
		if strings.Contains(a, "files") {
			t.Errorf("unexpected file mount without files: %q", a)
		}
	}
}

func TestRexKrunRunnerRejectsBadFilePaths(t *testing.T) {
	for _, m := range []FileMount{
		{HostPath: "relative", GuestPath: "/root/.config/a.json"},
		{HostPath: "/state/files/0", GuestPath: "relative/a.json"},
		{HostPath: "/state/files/0", GuestPath: "/root/.config/../a.json"},
		{HostPath: "/state/files/0", GuestPath: "/"},
		{HostPath: "/state/files/0:1", GuestPath: "/root/.config/a.json"},
		{HostPath: "/state/files/0", GuestPath: "/root/.config/a,rw"},
	} {
		_, err := (&RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatal("rex called with a bad file mount")
			return nil, 0, nil
		}}).Run(context.Background(), RunRequest{Label: "x", Image: "img", Files: []FileMount{m}})
		if !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(%+v) = %v, want ErrNotStarted", m, err)
		}
	}
}

func TestSessionOpen(t *testing.T) {
	r := &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		if !slices.Equal(args, []string{"ls", "--json"}) {
			t.Errorf("args = %v", args)
		}
		return []byte(`{"sessions":[{"session_id":"session:a","label":"x"}]}`), 0, nil
	}}
	for id, want := range map[string]bool{"session:a": true, "session:b": false} {
		if got, err := r.SessionOpen(context.Background(), id); err != nil || got != want {
			t.Errorf("SessionOpen(%s) = %v, %v", id, got, err)
		}
	}
}

// TestRexKrunRunnerRemovesContainer checks that a microVM doesn't outlive its
// session: ending a Rex session leaves the container running.
func TestRexKrunRunnerRemovesContainer(t *testing.T) {
	const (
		created = `{"session_id":"session:abc","initial_windows":[{"window_id":"w","block_ids":["block:xyz"]}]}`
		open    = `{"sessions":[{"session_id":"session:abc"}]}`
		gone    = `{"sessions":[]}`
	)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	for _, tc := range []struct {
		name     string
		ctx      context.Context
		keepOpen bool
		sessions string
		lsErr    error
		want     bool
	}{
		{name: "session closed after the run", want: true},
		{name: "session closed by a person", keepOpen: true, sessions: gone, want: true},
		{name: "session kept open", keepOpen: true, sessions: open},
		{name: "sessions can't be listed", keepOpen: true, lsErr: errors.New("no server")},
		{name: "time is up", ctx: expired, want: true},
		{name: "hl-agentd stops", ctx: canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			var ended []string
			r := &RexKrunRunner{Exec: func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
				switch args[0] {
				case "new":
					return []byte(created), 0, nil
				case "wait":
					return nil, 1, errors.New("exit status 1")
				case "ls":
					return []byte(tc.sessions), 0, tc.lsErr
				}
				if err := ctx.Err(); err != nil {
					t.Errorf("%s called with a done context: %v", args[0], err)
				}
				ended = append(ended, strings.Join(append([]string{name}, args...), " "))
				return nil, 0, nil
			}}
			if _, err := r.Run(ctx, RunRequest{Label: "x", Image: "img", KeepOpen: tc.keepOpen, ContainerName: "hl-agents_x"}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			var want []string
			if tc.want {
				if !tc.keepOpen {
					want = append(want, "/usr/local/bin/rex kill session:abc")
				}
				want = append(want, "/usr/bin/podman rm --force --ignore --time 0 hl-agents_x")
			}
			if !slices.Equal(ended, want) {
				t.Errorf("ended with %q, want %q", ended, want)
			}
		})
	}
}

// TestRexKrunRunnerRemovesContainerOfFinishedAgent covers an agent whose CLI
// waits for input once it's done, and so never exits by itself.
func TestRexKrunRunnerRemovesContainerOfFinishedAgent(t *testing.T) {
	f := newFakeRex()
	stop := make(chan struct{})
	close(stop)
	r := &RexKrunRunner{Exec: f.exec, Poll: time.Millisecond}
	res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", KeepOpen: true, Close: stop, ContainerName: "hl-agents_x"})
	if err != nil || !res.Closed {
		t.Fatalf("Run = %+v, %v; want closed", res, err)
	}
	if n := f.count("rm"); n != 1 {
		t.Errorf("container removals = %d, want 1: %v", n, f.calls)
	}
}

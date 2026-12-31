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
	"testing/synctest"
	"time"
)

func TestRexKrunRunner(t *testing.T) {
	var calls [][]string
	var envContent string
	r := &RexKrunRunner{
		Exec: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(calls) == 1 {
				if i := slices.Index(args, "--env-file"); i >= 0 {
					b, err := os.ReadFile(args[i+1])
					if err != nil {
						t.Fatalf("read env file: %v", err)
					}
					envContent = string(b)
				}
				return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"window:1","block_ids":["block:xyz"]}]}`), 0, nil
			}
			return []byte(`{"exit_code":42}`), 42, errors.New("exit status 42")
		},
	}

	res, err := r.Run(context.Background(), RunRequest{
		Label:    "homelab-fix",
		Image:    "ghcr.io/pdeslaur/agent-claude:latest",
		Command:  []string{"claude"},
		WorkDir:  "/var/lib/hl-agents/worktrees/run-1",
		Network:  "hl-agents",
		ProxyURL: "http://hl-agentd-proxy:3128",
		TTL:      15 * time.Minute,
		KeepOpen: time.Minute,
		Mounts: []Mount{
			{
				Name:      "sign-in file",
				HostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json",
				GuestPath: "/root/.claude/.credentials.json",
				ReadOnly:  true,
				Relabel:   RelabelShared,
			},
			{
				Name:      "usage folder",
				HostPath:  "/var/lib/hl-agents/state/usage/claude",
				GuestPath: "/run/hl-agents/usage",
				Relabel:   RelabelShared,
			},
			{
				Name:      "question folder",
				HostPath:  "/var/lib/hl-agents/state/questions/runs/issue-1-123",
				GuestPath: "/run/hl-agents/question",
				Relabel:   RelabelPrivate,
			},
			{
				Name:      "findings folder",
				HostPath:  "/var/lib/hl-agents/state/findings/path-internal-123",
				GuestPath: "/run/hl-agents/findings",
				Relabel:   RelabelPrivate,
			},
			{
				Name:      "question tool",
				HostPath:  "/var/lib/hl-agents/bin/hl-agentd",
				GuestPath: "/run/hl-agents/bin/hl-agentd",
				ReadOnly:  true,
				Relabel:   RelabelShared,
			},
		},
		ExtraEnv: map[string]string{
			"GH_TOKEN": "tok-runner",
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
		"krun.use_passt=1",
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
		"/var/lib/hl-agents/state/findings/path-internal-123:/run/hl-agents/findings:Z",
		// Read-only, with a shared label, since every run mounts the binary.
		"/var/lib/hl-agents/bin/hl-agentd:/run/hl-agents/bin/hl-agentd:ro,z",
		"ghcr.io/pdeslaur/agent-claude:latest",
		"claude",
	} {
		if !slices.Contains(newCall, want) {
			t.Errorf("rex new args missing %q: %v", want, newCall)
		}
	}
	if want := "GH_TOKEN=tok-runner\n"; !strings.Contains(envContent, want) {
		t.Errorf("env file missing %q: %q", want, envContent)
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

func TestRexKrunRunnerEnvDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "env")
	var envPath string
	r := &RexKrunRunner{
		EnvDir: dir,
		Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			envPath = args[slices.Index(args, "--env-file")+1]
			return nil, 1, errors.New("boom")
		},
	}
	_, _ = r.Run(context.Background(), RunRequest{Label: "x", Image: "img", ContainerName: "hl-agents_dev_1", ExtraEnv: map[string]string{"A": "b"}})
	if filepath.Dir(envPath) != dir || !strings.HasPrefix(filepath.Base(envPath), "hl-agents_dev_1-") {
		t.Errorf("env file = %s, want one named after the container in %s", envPath, dir)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("env folder = %v, %v, want mode 0700", st, err)
	}
}

func TestRexKrunRunnerCloseSession(t *testing.T) {
	for _, tt := range []struct {
		name    string
		killErr error
		ls      string
		lsErr   error
		wantErr bool
	}{
		{name: "closed"},
		{name: "already gone", killErr: errors.New("no session"), ls: `{"sessions":[{"session_id":"other"}]}`},
		{name: "still open", killErr: errors.New("denied"), ls: `{"sessions":[{"session_id":"s"}]}`, wantErr: true},
		{name: "can't tell", killErr: errors.New("no server"), lsErr: errors.New("no server"), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
				if args[0] == "kill" {
					return nil, 0, tt.killErr
				}
				return []byte(tt.ls), 0, tt.lsErr
			}}
			if err := r.closeSession(t.Context(), "s"); (err != nil) != tt.wantErr {
				t.Errorf("closeSession = %v, want error %t", err, tt.wantErr)
			}
		})
	}
}

func TestRexKrunRunnerNoEnvFileWhenEmpty(t *testing.T) {
	r := &RexKrunRunner{}
	if args := r.podmanCommand(RunRequest{Label: "x", Image: "img"}, ""); slices.Contains(args, "--env-file") {
		t.Errorf("unexpected --env-file: %v", args)
	}
}

func TestRexKrunRunnerTranscriptsAndName(t *testing.T) {
	r := &RexKrunRunner{}
	args := r.podmanCommand(RunRequest{
		Label:         "issue-18",
		Image:         "img",
		ContainerName: "hl-agents_issue-worker_issue-18_20261220T100000Z-00ab",
		Mounts: []Mount{{
			Name:      "transcript folder",
			HostPath:  "/var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T100000Z-00ab",
			GuestPath: "/root/.claude/projects",
			Relabel:   RelabelPrivate,
		}},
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

func TestRexKrunRunnerMemory(t *testing.T) {
	args := (&RexKrunRunner{}).podmanCommand(RunRequest{Label: "x", Image: "img", MemoryMiB: 4096}, "")
	i := slices.Index(args, "krun.ram_mib=4096")
	if i < 1 || args[i-1] != "--annotation" || i > slices.Index(args, "img") {
		t.Errorf("args = %v, want --annotation krun.ram_mib=4096 before the image", args)
	}

	args = (&RexKrunRunner{}).podmanCommand(RunRequest{Label: "x", Image: "img"}, "")
	if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "krun.ram_mib=") }) {
		t.Errorf("args = %v, want no krun.ram_mib without MemoryMiB", args)
	}
}

func TestRexKrunRunnerNoNameOrMountsByDefault(t *testing.T) {
	args := (&RexKrunRunner{}).podmanCommand(RunRequest{Label: "x", Image: "img"}, "")
	if slices.Contains(args, "--name") {
		t.Errorf("unexpected --name: %v", args)
	}
	if slices.Contains(args, "-v") {
		t.Errorf("unexpected mount: %v", args)
	}
}

func TestRexKrunRunnerRejectsBadMountPaths(t *testing.T) {
	for _, m := range []Mount{
		{Name: "transcript folder", HostPath: "relative", GuestPath: "/root/.claude/projects", Relabel: RelabelPrivate},
		{Name: "transcript folder", HostPath: "/a:/etc", GuestPath: "/root/.claude/projects", Relabel: RelabelPrivate},
		{Name: "transcript folder", HostPath: "/a", GuestPath: "/root/x,ro", Relabel: RelabelPrivate},
		{Name: "transcript folder", HostPath: "/a", GuestPath: "/", Relabel: RelabelPrivate},
		{Name: "transcript folder", HostPath: "/a", GuestPath: "/root/../etc", Relabel: RelabelPrivate},
		{Name: "question tool", HostPath: "hl-agentd", GuestPath: "/run/hl-agents/bin/hl-agentd", ReadOnly: true},
		{Name: "question tool", HostPath: "/opt/a:b/hl-agentd", GuestPath: "/run/hl-agents/bin/hl-agentd", ReadOnly: true},
		{Name: "question tool", HostPath: "/opt/hl-agentd,rw", GuestPath: "/run/hl-agents/bin/hl-agentd", ReadOnly: true},
		{Name: "skill folder", HostPath: "/state/skills/a", GuestPath: "/root/.claude/skills/../a", ReadOnly: true, Relabel: RelabelPrivate},
		{Name: "skill folder", HostPath: "/state/skills/a,b", GuestPath: "/root/.claude/skills/a", ReadOnly: true, Relabel: RelabelPrivate},
		{Name: "file", HostPath: "/state/files/0", GuestPath: "relative/a.json", ReadOnly: true, Relabel: RelabelPrivate},
		{Name: "file", HostPath: "/state/files/0", GuestPath: "/root/.config/a,rw", ReadOnly: true, Relabel: RelabelPrivate},
		{Name: "bad relabel", HostPath: "/a", GuestPath: "/b", Relabel: Relabel("rw")},
	} {
		r := &RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatalf("ran with %+v", m)
			return nil, 0, nil
		}}
		_, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", Mounts: []Mount{m}})
		if !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(%+v) = %v, want ErrNotStarted", m, err)
		}
		if err != nil && !strings.Contains(err.Error(), m.Name) {
			t.Errorf("error %q doesn't name mount %q", err, m.Name)
		}
	}
}

func TestRexKrunRunnerRejectsBadExtraEnv(t *testing.T) {
	for _, env := range []map[string]string{
		{"": "value"},
		{"A=B": "value"},
		{"A\nB": "value"},
		{"A\rB": "value"},
		{"A": "value\nB=injected"},
		{"A": "value\rB=injected"},
	} {
		r := &RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatalf("ran with ExtraEnv %q", env)
			return nil, 0, nil
		}}
		_, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", ExtraEnv: env})
		if !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(ExtraEnv=%q) = %v, want ErrNotStarted", env, err)
		}
	}
}

func TestRexKrunRunnerWorkDirValidation(t *testing.T) {
	// A trailing slash is cleaned rather than rejected.
	var newCall []string
	r := &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		if args[0] == "new" {
			newCall = args
			return []byte(`{"session_id":"s","initial_windows":[{"window_id":"w","block_ids":["b"]}]}`), 0, nil
		}
		return nil, 0, nil
	}}
	if _, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", WorkDir: "/tmp/work/"}); err != nil {
		t.Fatalf("Run with trailing slash: %v", err)
	}
	if !slices.Contains(newCall, "/tmp/work:/work:Z") {
		t.Errorf("cleaned WorkDir missing from %v", newCall)
	}

	for _, bad := range []string{"relative", "/", "/tmp/a:b", "/tmp/a,ro"} {
		_, err := (&RexKrunRunner{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
			t.Fatalf("ran with bad WorkDir %q", bad)
			return nil, 0, nil
		}}).Run(context.Background(), RunRequest{Label: "x", Image: "img", WorkDir: bad})
		if !errors.Is(err, ErrNotStarted) {
			t.Errorf("Run(WorkDir=%q) = %v, want ErrNotStarted", bad, err)
		}
	}
}

// fakeRex plays a Rex server for one session whose process only ends when the session is killed or exit is closed.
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
			return []byte(`{"exit_code":143}`), 143, errors.New("exit status 143")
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

func finishRun(t *testing.T, f *fakeRex, dir string) (RunResult, error) {
	t.Helper()
	r := &RexKrunRunner{Exec: f.exec}
	return r.Run(context.Background(), RunRequest{
		Label:     "x",
		Image:     "img",
		FinishDir: dir,
		KeepOpen:  2 * time.Minute,
		Mounts: []Mount{{
			Name:      "finish folder",
			HostPath:  dir,
			GuestPath: FinishGuestDir,
			Relabel:   RelabelPrivate,
		}},
	})
}

func writeFinished(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, FinishFileName), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRexKrunRunnerClosesFinishedSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeRex()
		dir := t.TempDir()
		writeFinished(t, dir)
		res, err := finishRun(t, f, dir)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !res.Closed || res.Exited || res.TimedOut {
			t.Errorf("result = %+v, want only closed", res)
		}
		if n := f.count("kill"); n != 1 {
			t.Errorf("kills = %d, want 1", n)
		}
		args := f.calls[0]
		want := dir + ":" + FinishGuestDir + ":Z"
		if i := slices.Index(args, want); i < 1 || args[i-1] != "-v" {
			t.Errorf("missing finish mount %q: %v", want, args)
		}
	})
}

func TestRexKrunRunnerNeverClosesWorkingAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeRex()
		go func() {
			time.Sleep(time.Hour)
			if f.count("kill") != 0 {
				t.Error("closed an agent that never finished")
			}
			close(f.exit)
		}()
		res, err := finishRun(t, f, t.TempDir())
		if err != nil || res.Closed || res.ExitCode != 0 {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		if n := f.count("kill"); n != 0 {
			t.Errorf("kills = %d, want 0, as the caller closes the session later: %v", n, f.calls)
		}
	})
}

func TestRexKrunRunnerLeavesExitedSessionOpen(t *testing.T) {
	f := newFakeRex()
	close(f.exit)
	r := &RexKrunRunner{Exec: f.exec}
	res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", KeepOpen: time.Minute})
	if err != nil || res.Closed || f.count("kill") != 0 {
		t.Fatalf("Run = %+v, %v; want it left open", res, err)
	}
}

func TestRexKrunRunnerClosesFinishedSessionRightAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeRex()
		dir := t.TempDir()
		writeFinished(t, dir)
		r := &RexKrunRunner{Exec: f.exec}
		started := time.Now()
		res, err := r.Run(t.Context(), RunRequest{Label: "x", Image: "img", FinishDir: dir})
		if err != nil || !res.Closed {
			t.Fatalf("Run = %+v, %v; want closed", res, err)
		}
		if took := time.Since(started); took != defaultPoll {
			t.Errorf("closed after %v, want at the first check, after %v", took, defaultPoll)
		}
		if slices.Contains(f.calls[0], "--keep-open") {
			t.Errorf("rex new = %q, want no --keep-open", f.calls[0])
		}
	})
}

// Close works without a finish folder.
func TestRexKrunRunnerClosesOnRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeRex()
		stop := make(chan struct{})
		go func() {
			time.Sleep(time.Hour)
			if f.count("kill") != 0 {
				t.Error("closed before Close was closed")
			}
			close(stop)
		}()
		r := &RexKrunRunner{Exec: f.exec}
		res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", Close: stop})
		if err != nil || !res.Closed {
			t.Fatalf("Run = %+v, %v; want closed", res, err)
		}
		if n := f.count("kill"); n != 1 {
			t.Errorf("kills = %d, want 1", n)
		}
	})
}

// closeRun runs an agent whose tab is due to close at the first check. rex ls always fails.
func closeRun(wait func(context.Context) ([]byte, int, error), kill func() error) (RunResult, error) {
	r := &RexKrunRunner{Exec: func(ctx context.Context, _ string, args ...string) ([]byte, int, error) {
		switch args[0] {
		case "new":
			return []byte(`{"session_id":"session:abc","initial_windows":[{"window_id":"w","block_ids":["block:xyz"]}]}`), 0, nil
		case "wait":
			return wait(ctx)
		case "kill":
			if err := kill(); err != nil {
				return nil, 1, err
			}
			return nil, 0, nil
		}
		return nil, 1, errors.New("exit status 1")
	}}
	stop := make(chan struct{})
	close(stop)
	// Not t.Context(), whose cancellation would hide a rex wait that Run leaves behind.
	return r.Run(context.Background(), RunRequest{Label: "x", Image: "img", KeepOpen: time.Minute, Close: stop})
}

func waitUntilCanceled(ctx context.Context) ([]byte, int, error) {
	<-ctx.Done()
	return nil, 1, ctx.Err()
}

func TestRexKrunRunnerReportsFailedClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		res, err := closeRun(waitUntilCanceled, func() error { return errors.New("exit status 1") })
		if err == nil || !strings.Contains(err.Error(), "close finished tab") || res.Closed {
			t.Errorf("Run = %+v, %v; want a close finished tab error and not closed", res, err)
		}
	})
}

func TestRexKrunRunnerKeepsExitResultWhenCloseFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exited := make(chan struct{})
		res, err := closeRun(func(context.Context) ([]byte, int, error) {
			<-exited
			return []byte(`{"exit_code":42}`), 42, errors.New("exit status 42")
		}, func() error {
			close(exited)
			synctest.Wait()
			return errors.New("exit status 1")
		})
		if err != nil || res.Closed || !res.Exited || res.ExitCode != 42 {
			t.Errorf("Run = %+v, %v; want exited with 42 and not closed", res, err)
		}
	})
}

func TestRexKrunRunnerStopsWaitingAfterClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		res, err := closeRun(waitUntilCanceled, func() error { return nil })
		if err != nil || !res.Closed {
			t.Errorf("Run = %+v, %v; want closed", res, err)
		}
		if took, want := time.Since(started), defaultPoll+closeTimeout; took != want {
			t.Errorf("Run took %v, want %v", took, want)
		}
	})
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

func TestRexKrunRunnerMounts(t *testing.T) {
	args := (&RexKrunRunner{}).podmanCommand(RunRequest{
		Label: "x",
		Image: "img",
		Mounts: []Mount{
			{HostPath: "/host/rw", GuestPath: "/guest/rw"},
			{HostPath: "/host/ro", GuestPath: "/guest/ro", ReadOnly: true},
			{HostPath: "/host/priv", GuestPath: "/guest/priv", Relabel: RelabelPrivate},
			{HostPath: "/host/shared", GuestPath: "/guest/shared", Relabel: RelabelShared},
			{HostPath: "/host/ro-priv", GuestPath: "/guest/ro-priv", ReadOnly: true, Relabel: RelabelPrivate},
			{HostPath: "/host/ro-shared", GuestPath: "/guest/ro-shared", ReadOnly: true, Relabel: RelabelShared},
		},
	}, "")
	img := slices.Index(args, "img")
	for _, want := range []string{
		"/host/rw:/guest/rw",
		"/host/ro:/guest/ro:ro",
		"/host/priv:/guest/priv:Z",
		"/host/shared:/guest/shared:z",
		"/host/ro-priv:/guest/ro-priv:ro,Z",
		"/host/ro-shared:/guest/ro-shared:ro,z",
	} {
		if j := slices.Index(args, want); j < 1 || args[j-1] != "-v" || j > img {
			t.Errorf("missing mount %q before the image: %v", want, args)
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

func TestSessionAlive(t *testing.T) {
	r := &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		if args[0] == "server" {
			return []byte(`{"started_at":"2026-12-22T05:35:39.714213734Z"}`), 0, nil
		}
		return []byte(`{"sessions":[{"session_id":"session:a"}]}`), 0, nil
	}}
	started := time.Date(2026, 12, 22, 5, 35, 39, 714213734, time.UTC)
	for _, tt := range []struct {
		name   string
		id     string
		opened time.Time
		want   bool
	}{
		{"open", "session:a", started.Add(time.Minute), true},
		{"closed", "session:b", started.Add(time.Minute), false},
		{"reopened by a Rex restart", "session:a", started.Add(-time.Minute), false},
	} {
		if got, err := r.SessionAlive(t.Context(), tt.id, tt.opened); err != nil || got != tt.want {
			t.Errorf("%s: SessionAlive = %v, %v, want %v", tt.name, got, err, tt.want)
		}
	}
}

func TestWaitResult(t *testing.T) {
	for _, tt := range []struct {
		name    string
		out     string
		code    int
		unknown bool
	}{
		{"agent exits with 3", `{"exit_code":3}`, 3, false},
		{"block already closed", "", 0, true},
	} {
		r := &RexKrunRunner{Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			if args[0] == "wait" {
				return []byte(tt.out), 3, errors.New("exit status 3")
			}
			return nil, 0, nil
		}}
		res, err := r.Wait(t.Context(), Tab{SessionID: "session:a", BlockID: "block:a"}, RunRequest{TTL: time.Hour})
		if res.ExitCode != tt.code || res.Exited == tt.unknown {
			t.Errorf("%s: Wait = %+v, want exit code %d, exited %t", tt.name, res, tt.code, !tt.unknown)
		}
		if (err != nil) != tt.unknown || errors.Is(err, errResultUnknown) != tt.unknown {
			t.Errorf("%s: Wait error = %v, want result unknown %t", tt.name, err, tt.unknown)
		}
	}
}

// Podman may not have read the file yet when hl-agentd stops.
func TestRexKrunRunnerKeepsEnvFileWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	dir := t.TempDir()
	r := &RexKrunRunner{Exec: newFakeRex().exec, EnvDir: dir}
	_, _ = r.Run(ctx, RunRequest{
		Label: "x", Image: "img", ContainerName: "c", ExtraEnv: map[string]string{"A": "b"},
		OnStart: func(Tab) { cancel() },
	})
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("env files = %v, %v, want one", files, err)
	}
}

// Ending a Rex session leaves its container running.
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
		keepOpen time.Duration
		sessions string
		lsErr    error
		// out is what rex wait prints, and took how long it waits.
		out  string
		took time.Duration
		// exited and timedOut are how the result says the run ended.
		exited, timedOut bool
		// kill and want are whether the session is closed and the container removed.
		kill, want bool
	}{
		{name: "session closed after the run", kill: true, want: true},
		{name: "session closed by a person", keepOpen: time.Minute, sessions: gone, want: true},
		{name: "session kept open", keepOpen: time.Minute, sessions: open},
		{name: "sessions can't be listed", keepOpen: time.Minute, lsErr: errors.New("no server")},
		{name: "agent exited", keepOpen: time.Minute, sessions: open, out: `{"exit_code":1}`, exited: true, want: true},
		{name: "agent exited as time ran out", keepOpen: time.Minute, sessions: open, out: `{"exit_code":1}`, took: time.Hour, exited: true, want: true},
		{name: "ttl reached", keepOpen: time.Minute, sessions: open, took: time.Hour, timedOut: true, kill: true, want: true},
		{name: "context expired", ctx: expired, keepOpen: time.Minute, sessions: open, timedOut: true, kill: true, want: true},
		{name: "hl-agentd stops", ctx: canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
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
						time.Sleep(tc.took)
						return []byte(tc.out), 1, errors.New("exit status 1")
					case "ls":
						return []byte(tc.sessions), 0, tc.lsErr
					}
					if err := ctx.Err(); err != nil {
						t.Errorf("%s called with a done context: %v", args[0], err)
					}
					ended = append(ended, strings.Join(append([]string{name}, args...), " "))
					return nil, 0, nil
				}}
				res, err := r.Run(ctx, RunRequest{Label: "x", Image: "img", TTL: time.Hour, KeepOpen: tc.keepOpen, ContainerName: "hl-agents_x"})
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if res.Exited != tc.exited || res.TimedOut != tc.timedOut {
					t.Errorf("result = %+v, want exited %t, timed out %t", res, tc.exited, tc.timedOut)
				}
				var want []string
				if tc.kill {
					want = append(want, "/usr/local/bin/rex kill session:abc")
				}
				if tc.want {
					want = append(want, "/usr/bin/podman rm --force --ignore --time 0 hl-agents_x")
				}
				if !slices.Equal(ended, want) {
					t.Errorf("ended with %q, want %q", ended, want)
				}
			})
		})
	}
}

// The agent's CLI waits for input once it's done, and so never exits by itself.
func TestRexKrunRunnerRemovesContainerOfFinishedAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeRex()
		stop := make(chan struct{})
		close(stop)
		r := &RexKrunRunner{Exec: f.exec}
		res, err := r.Run(context.Background(), RunRequest{Label: "x", Image: "img", KeepOpen: time.Minute, Close: stop, ContainerName: "hl-agents_x"})
		if err != nil || !res.Closed {
			t.Fatalf("Run = %+v, %v; want closed", res, err)
		}
		if n := f.count("rm"); n != 1 {
			t.Errorf("container removals = %d, want 1: %v", n, f.calls)
		}
	})
}

func TestRexKrunRunnerErrors(t *testing.T) {
	fails := func(context.Context, string, ...string) ([]byte, int, error) {
		return nil, 7, errors.New("exit status 7: boom\n")
	}
	prints := func(out string) ExecFunc {
		return func(context.Context, string, ...string) ([]byte, int, error) { return []byte(out), 0, nil }
	}
	run := func(r *RexKrunRunner) error {
		_, err := r.Run(t.Context(), RunRequest{Label: "x", Image: "img"})
		return err
	}
	open := func(r *RexKrunRunner) error {
		_, err := r.SessionOpen(t.Context(), "s")
		return err
	}
	for _, tt := range []struct {
		name string
		exec ExecFunc
		call func(*RexKrunRunner) error
		want string
	}{
		{"new fails", fails, run, "rex new failed (exit 7): exit status 7: boom\n"},
		{"new prints no JSON", prints("oops"), run, "parse rex new output: invalid character 'o' looking for beginning of value"},
		{"new prints no block", prints(`{"session_id":"s"}`), run, `rex new returned incomplete response: {"session_id":"s"}`},
		{"ls fails", fails, open, "rex ls failed: exit status 7: boom\n"},
		{"ls prints no JSON", prints("oops"), open, "parse rex ls output: invalid character 'o' looking for beginning of value"},
	} {
		if err := tt.call(&RexKrunRunner{Exec: tt.exec}); err == nil || err.Error() != tt.want {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestRexKrunRunnerCommandFails(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fails")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho boom >&2\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &RexKrunRunner{RexBin: bin, PodmanBin: bin}

	_, openErr := r.SessionOpen(t.Context(), "s")
	_, containersErr := r.Containers(t.Context())
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"SessionOpen", openErr, "rex ls failed: exit status 7: boom"},
		{"Containers", containersErr, "podman ps failed: exit status 7: boom"},
		{"RemoveContainer", r.RemoveContainer(t.Context(), "c"), "podman rm failed: exit status 7: boom"},
	} {
		if tt.err == nil || tt.err.Error() != tt.want {
			t.Errorf("%s: err = %v, want %q", tt.name, tt.err, tt.want)
		}
	}
}

package runner

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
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
		"/var/lib/hl-agents/oauth/claude/.credentials.json:/root/.claude/.credentials.json:ro,Z",
		"/var/lib/hl-agents/worktrees/run-1:/work:Z",
		"/var/lib/hl-agents/state/usage/claude:/run/hl-agents/usage:z",
		"/var/lib/hl-agents/state/questions/runs/issue-1-123:/run/hl-agents/question:Z",
		"HL_AGENTS_QUESTION_FILE=/run/hl-agents/question/question.md",
		"ghcr.io/pdeslaur/agent-claude:latest",
		"claude",
	} {
		if !slices.Contains(newCall, want) {
			t.Errorf("rex new args missing %q: %v", want, newCall)
		}
	}

	waitCall := calls[1]
	wantWait := []string{"/usr/local/bin/rex", "wait", "--json", "--for", "15m0s", "block:xyz"}
	if !slices.Equal(waitCall, wantWait) {
		t.Errorf("wait call = %v, want %v", waitCall, wantWait)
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

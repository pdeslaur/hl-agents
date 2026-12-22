package dispatcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// statRunner records the run requests and checks the transcript folder exists
// while the guest is running.
type statRunner struct {
	t    *testing.T
	reqs []runner.RunRequest
	exit int
}

func (r *statRunner) Run(_ context.Context, req runner.RunRequest) (runner.RunResult, error) {
	r.reqs = append(r.reqs, req)
	if ms := mountsNamed(req, "transcript folder"); len(ms) == 1 {
		m := ms[0]
		st, err := os.Lstat(m.HostPath)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			r.t.Errorf("transcript folder during run: %v, %v", st, err)
		}
		// What a guest can do to the folder mounted in it.
		_ = os.Chmod(m.HostPath, 0o777)
		_ = os.WriteFile(filepath.Join(m.HostPath, "session.jsonl"), []byte("{}\n"), 0o644)
	}
	return runner.RunResult{SessionID: "session:1", BlockID: "block:1", ExitCode: r.exit}, nil
}

func newTranscriptServer(t *testing.T, r runner.Runner) (*Server, string) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "state")
	return &Server{
		Config: fleet.Config{
			WorkDir:  t.TempDir(),
			StateDir: stateDir,
			Agents: map[string]fleet.Agent{
				"issue-worker": {CLIs: []fleet.CLI{{Image: "ghcr.io/example/agent-claude:latest"}}, DailyCap: 10},
				"other":        {CLIs: []fleet.CLI{{Image: "ghcr.io/example/agent-other:latest", TranscriptPath: "/home/agent/.sessions"}}, DailyCap: 10},
			},
		},
		Runner: r,
	}, stateDir
}

func TestDispatchKeepsTranscripts(t *testing.T) {
	fr := &statRunner{t: t, exit: 1}
	srv, stateDir := newTranscriptServer(t, fr)
	ctx := context.Background()

	first, err := srv.Dispatch(ctx, DispatchRequest{Agent: "issue-worker", Label: "issue-18"})
	if err != nil {
		t.Fatal(err)
	}
	retry, err := srv.Dispatch(ctx, DispatchRequest{Agent: "issue-worker", Label: "issue-18"})
	if err != nil {
		t.Fatal(err)
	}

	agentDir := filepath.Join(transcript.Root(stateDir), "issue-worker")
	for i, rec := range []RunRecord{first, retry} {
		if rec.Status != "failed" {
			t.Errorf("run %d status = %q, want failed", i, rec.Status)
		}
		if filepath.Dir(rec.TranscriptDir) != agentDir || !strings.HasPrefix(filepath.Base(rec.TranscriptDir), "issue-18_") {
			t.Errorf("run %d transcriptDir = %q, want under %s", i, rec.TranscriptDir, agentDir)
		}
		req := fr.reqs[i]
		want := runner.Mount{Name: "transcript folder", HostPath: rec.TranscriptDir, GuestPath: "/root/.claude/projects", Relabel: runner.RelabelPrivate}
		if got, ok := mountAt(req, "/root/.claude/projects"); !ok || got != want {
			t.Errorf("run %d transcripts = %+v (ok=%v), want %+v", i, got, ok, want)
		}
		if rec.ContainerName == "" || req.ContainerName != rec.ContainerName {
			t.Errorf("run %d container name = %q, record has %q", i, req.ContainerName, rec.ContainerName)
		}
		// The transcript is kept, and the folder is private again.
		if _, err := os.Stat(filepath.Join(rec.TranscriptDir, "session.jsonl")); err != nil {
			t.Errorf("run %d transcript not kept: %v", i, err)
		}
		if st, _ := os.Stat(rec.TranscriptDir); st.Mode().Perm() != 0o700 {
			t.Errorf("run %d folder mode = %o after the run, want 700", i, st.Mode().Perm())
		}
	}
	if first.TranscriptDir == retry.TranscriptDir || first.ContainerName == retry.ContainerName {
		t.Errorf("a retry reused %q / %q", first.TranscriptDir, first.ContainerName)
	}
	for _, dir := range []string{transcript.Root(stateDir), agentDir} {
		if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %o, want 700", dir, st.Mode().Perm())
		}
	}

	// Each run mounts its own folder, at the agent's guest path.
	rec, err := srv.Dispatch(ctx, DispatchRequest{Agent: "other", Label: "x"})
	if err != nil {
		t.Fatal(err)
	}
	last := fr.reqs[len(fr.reqs)-1]
	if got, ok := mountAt(last, "/home/agent/.sessions"); !ok || got.HostPath != rec.TranscriptDir {
		t.Errorf("transcripts = %+v (ok=%v)", got, ok)
	}
}

func TestDispatchRecordsTranscriptsOfEarlyFailures(t *testing.T) {
	srv, _ := newTranscriptServer(t, &statRunner{t: t})
	srv.Config.Agents["issue-worker"] = fleet.Agent{CLIs: []fleet.CLI{{Image: "img"}}, DailyCap: 10, STSIdentity: "x", Repos: []string{"example/app"}}
	rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "issue-worker"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "failed" {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if st, err := os.Stat(rec.TranscriptDir); err != nil || !st.IsDir() {
		t.Errorf("transcript folder %q of a failed run: %v", rec.TranscriptDir, err)
	}
}

func TestPruneTranscriptsUsesRetention(t *testing.T) {
	srv, stateDir := newTranscriptServer(t, &statRunner{t: t})
	root := transcript.Root(stateDir)
	now := time.Now()
	old := transcript.NewRun(root, "issue-worker", "a", now.AddDate(0, 0, -8))
	recent := transcript.NewRun(root, "issue-worker", "b", now.AddDate(0, 0, -6))
	active := transcript.NewRun(root, "issue-worker", "c", now.AddDate(0, 0, -100))
	for _, r := range []transcript.Run{old, recent, active} {
		if err := transcript.Create(root, r); err != nil {
			t.Fatal(err)
		}
	}
	srv.activeTranscripts = map[string]bool{active.Dir: true}

	// With the default retention, nothing under 90 days goes.
	srv.PruneTranscripts(context.Background(), now)
	for _, dir := range []string{old.Dir, recent.Dir, active.Dir} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s deleted under default retention: %v", dir, err)
		}
	}

	srv.Config.TranscriptRetentionDays = 7
	srv.PruneTranscripts(context.Background(), now)
	if _, err := os.Stat(old.Dir); !os.IsNotExist(err) {
		t.Errorf("%s survived a 7-day retention: %v", old.Dir, err)
	}
	for _, dir := range []string{recent.Dir, active.Dir} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s deleted: %v", dir, err)
		}
	}
}

func TestNoTranscriptsWithoutStateDir(t *testing.T) {
	fr := &statRunner{t: t}
	srv := &Server{
		Config: fleet.Config{WorkDir: t.TempDir(), Agents: map[string]fleet.Agent{"a": {CLIs: []fleet.CLI{{Image: "img"}}, DailyCap: 1}}},
		Runner: fr,
	}
	rec, err := srv.Dispatch(context.Background(), DispatchRequest{Agent: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.TranscriptDir != "" || len(mountsNamed(fr.reqs[0], "transcript folder")) != 0 {
		t.Errorf("transcripts without a state dir: %+v, %+v", rec, fr.reqs[0])
	}
}

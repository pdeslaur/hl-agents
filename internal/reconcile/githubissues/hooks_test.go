package githubissues

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// watched prepares a run of worker on issue 1, and returns its question folder.
func watched(t *testing.T, ctx context.Context, qs *Questions) (run reconcile.Watcher, dir string) {
	t.Helper()
	run = qs.Hooks("worker", askingAgent(), askRepo, 1).(reconcile.Watcher)
	extras, err := run.Before(ctx)
	if err != nil {
		t.Fatalf("Before() error = %v", err)
	}
	if len(extras.Folders) != 1 || len(extras.Tools) != 1 || extras.Tools[0].Name != askquestion.Name {
		t.Fatalf("Before() = %+v, want the question folder and tool", extras)
	}
	return run, extras.Folders[0].HostPath
}

func writeQuestion(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, askquestion.JSONFileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestQuestionPostedAtFirstValidRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		ctx := clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&log, nil)))
		qs, gh := newQuestions(t, new([]string))
		run, dir := watched(t, ctx, qs)
		done, stop := run.Watch(ctx, "")
		for _, step := range []struct {
			content string
			posts   int
		}{
			{`not json`, 0},
			{`{"question": "Which flag?", "options": ["--foo", "--bar"], "recommendation": 1}`, 1},
		} {
			writeQuestion(t, dir, step.content)
			time.Sleep(defaultPoll)
			synctest.Wait()
			if posts := gh.Comments(1); len(posts) != step.posts {
				t.Fatalf("posts after reading %q = %d, want %d", step.content, len(posts), step.posts)
			}
		}
		select {
		case <-done:
		default:
			t.Error("done isn't closed after the question was posted")
		}
		if !stop(true) {
			t.Error("stop() = false, want true: the question was posted")
		}
		run.After(ctx, reconcile.End{Result: reconcile.Succeeded, ExitCode: 1})
		if want := `msg="run ended after its question" agent=worker label=issue-1 exitCode=1`; !strings.Contains(log.String(), want) {
			t.Errorf("log = %s, want %s", log.String(), want)
		}
	})
}

// A run that can't be picked up ends without its question.
func TestAfterPostsNothing(t *testing.T) {
	qs, gh := newQuestions(t, new([]string))
	run, dir := watched(t, t.Context(), qs)
	writeQuestion(t, dir, `{"question": "Which flag?", "options": ["--foo", "--bar"], "recommendation": 1}`)
	run.After(t.Context(), reconcile.End{Result: reconcile.Failed})
	if posts := gh.Comments(1); len(posts) != 0 {
		t.Errorf("posts = %+v, want none", posts)
	}
}

func TestRunGoesOnWithoutQuestions(t *testing.T) {
	for name, tt := range map[string]struct {
		breakIt func(t *testing.T, qs *Questions)
		want    string
	}{
		"questions off": {func(_ *testing.T, qs *Questions) { qs.ToolBinary = "" }, "questions are off for this run"},
		"no folder": {func(t *testing.T, qs *Questions) {
			if err := os.WriteFile(filepath.Join(qs.StateDir, "questions"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "create question folder failed"},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			ctx := clog.WithLogger(t.Context(), clog.New(slog.NewTextHandler(&log, nil)))
			qs, _ := newQuestions(t, new([]string))
			tt.breakIt(t, qs)
			run := qs.Hooks("worker", askingAgent(), askRepo, 1).(reconcile.Watcher)
			extras, err := run.Before(ctx)
			if err != nil || len(extras.Folders) != 0 || len(extras.Tools) != 0 {
				t.Errorf("Before() = %+v, %v, want no folder, tool or error", extras, err)
			}
			done, stop := run.Watch(ctx, "")
			if done != nil || stop(true) {
				t.Error("Watch() can end the run, want it not to")
			}
			if n := strings.Count(log.String(), tt.want); n != 1 {
				t.Errorf("%q logged %d times, want once: %s", tt.want, n, log.String())
			}
		})
	}
}

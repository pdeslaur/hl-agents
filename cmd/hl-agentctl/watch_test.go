package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

func TestGroupText(t *testing.T) {
	now := time.Date(2026, 12, 20, 16, 59, 10, 0, time.UTC)
	run := func(agent, status string, start, took time.Duration) dispatcher.RunRecord {
		r := dispatcher.RunRecord{Agent: agent, Status: status, StartedAt: now.Truncate(24 * time.Hour).Add(start)}
		if took > 0 {
			end := r.StartedAt.Add(took)
			r.FinishedAt = &end
		}
		return r
	}
	failed := run("triage", "failed", -time.Hour, time.Hour+2*time.Minute+3*time.Second)
	failed.Error = "mint \x1b[2Jtoken:\nocto-sts 403"
	exited := run("worker", "failed", 16*time.Hour, 5*time.Second)
	exited.ExitCode = 3
	interrupted := run("worker", "failed", 16*time.Hour, 0)
	interrupted.Error = "interrupted"

	const key = "example/app #118"
	oneRun := []dispatcher.RunRecord{run("triage", "succeeded", 16*time.Hour+30*time.Minute, 3*time.Minute+2*time.Second)}
	oneRun[0].Work = "#118"
	fixer := run("pr-fixer", "running", 16*time.Hour+58*time.Minute, 0)
	fixer.Work = "PR #156"
	hostile := oneRun[0]
	hostile.Work = "docs\x1b[2J\t\u009b1m\n\u202eapi"
	const oneRunText = "\nAGENT   WORK  STARTED  TOOK   RESULT\ntriage  #118  16:30    3m02s  succeeded\n"
	for _, tt := range []struct {
		name  string
		group dispatcher.GroupRuns
		want  string
	}{
		{"running run and pull request", dispatcher.GroupRuns{
			Key: key, Title: "Imports skip the last row", URL: "https://github.com/example/app/issues/118", PullRequest: 156,
			Runs: append(oneRun[:1:1], fixer),
		}, `example/app #118  Imports skip the last row
https://github.com/example/app/issues/118
Pull request  #156

AGENT     WORK     STARTED  TOOK   RESULT
triage    #118     16:30    3m02s  succeeded
pr-fixer  PR #156  16:58    1m10s  running
`},
		{"no pull request", dispatcher.GroupRuns{Key: key, Title: "Retry", Runs: oneRun}, "example/app #118  Retry\n" + oneRunText},
		{"failed runs", dispatcher.GroupRuns{Key: key, Runs: []dispatcher.RunRecord{failed, exited, interrupted}}, `example/app #118

AGENT   WORK  STARTED           TOOK      RESULT
triage  -     2026-12-19 23:00  1h02m03s  failed: mint [2Jtoken: octo-sts 403
worker  -     16:00             0m05s     failed: exit code 3
worker  -     16:00             -         failed: interrupted
`},
		{"long title", dispatcher.GroupRuns{Key: key, Title: strings.Repeat("a", 300), Runs: oneRun}, "example/app #118  " + strings.Repeat("a", 120) + "\n" + oneRunText},
		{"control characters", dispatcher.GroupRuns{Key: key, Title: "Fix\x1b]0;x\x07\r\n\u202elogin", URL: "https://x/\x1b[2J", Runs: oneRun}, "example/app #118  Fix]0;x login\n" + oneRunText},
		{"control characters in work", dispatcher.GroupRuns{Key: key, Runs: []dispatcher.RunRecord{hostile}}, "example/app #118\n\nAGENT   WORK            STARTED  TOOK   RESULT\ntriage  docs[2J 1m api  16:30    3m02s  succeeded\n"},
		{"no runs", dispatcher.GroupRuns{Key: key}, "example/app #118\n\nNo runs yet. Waiting for the first one.\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := groupText(tt.group, now); got != tt.want {
				t.Errorf("text = %q, want %q", got, tt.want)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key = "example/app #118"
		start := time.Now()
		end := start.Add(time.Minute)
		group := dispatcher.GroupRuns{Key: key, Runs: []dispatcher.RunRecord{{Agent: "triage", Status: "succeeded", StartedAt: start, FinishedAt: &end}}}
		// mu guards what the test shares with cmdWatch.
		var mu sync.Mutex
		var out strings.Builder
		down := false
		mux := http.NewServeMux()
		mux.HandleFunc("GET /groups/{key}", func(w http.ResponseWriter, r *http.Request) {
			if got := r.PathValue("key"); got != key {
				t.Errorf("key = %q, want %q", got, key)
			}
			_ = json.NewEncoder(w).Encode(group)
		})
		client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			if down {
				return nil, errors.New("connection refused")
			}
			return handlerTransport{mux}.RoundTrip(r)
		})}

		ctx, cancel := context.WithCancel(t.Context())
		screen := writerFunc(func(b []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return out.Write(b)
		})
		done := make(chan error)
		// next makes change, and returns what was drawn in the seconds after it.
		next := func(change func()) string {
			mu.Lock()
			out.Reset()
			change()
			mu.Unlock()
			time.Sleep(5 * time.Second)
			mu.Lock()
			defer mu.Unlock()
			return out.String()
		}

		watch := func() { go func() { done <- cmdWatch(ctx, client, screen, []string{key}) }() }
		if got := next(watch); strings.Count(got, clearScreen) != 1 || !strings.Contains(got, "triage") {
			t.Errorf("first list = %q, want it drawn once", got)
		}
		if got := next(func() { down = true }); strings.Count(got, clearScreen) != 1 || !strings.Contains(got, "triage") || !strings.Contains(got, "connection refused") {
			t.Errorf("while hl-agentd is down = %q, want the last list and the reason, drawn once", got)
		}
		if got := next(func() { down, group.PullRequest = false, 156 }); !strings.Contains(got, "#156") || strings.Contains(got, "connection refused") {
			t.Errorf("once hl-agentd is back = %q, want the new list", got)
		}
		if got := next(func() {}); got != "" {
			t.Errorf("drew %q, want nothing when nothing changed", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("cmdWatch() = %v, want nil", err)
		}
	})
}

func TestWatchNeedsQuotedIssue(t *testing.T) {
	for _, args := range [][]string{nil, {"example/app"}, {"example/app", "#118"}} {
		if err := cmdWatch(t.Context(), http.DefaultClient, &strings.Builder{}, args); err == nil {
			t.Errorf("cmdWatch(%q) succeeded, want an error", args)
		}
	}
}

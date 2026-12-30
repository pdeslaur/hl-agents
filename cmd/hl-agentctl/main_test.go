package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

type listCommand struct {
	run     func(*http.Client, io.Writer) error
	pattern string
}

var (
	agentsCommand = listCommand{cmdAgents, "GET /agents"}
	runsCommand   = listCommand{cmdRuns, "GET /runs"}
)

// output returns what cmd prints when hl-agentd answers its pattern, and nothing else, with status and body.
func output(cmd listCommand, status int, body string) (string, error) {
	mux := http.NewServeMux()
	mux.HandleFunc(cmd.pattern, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	var out strings.Builder
	err := cmd.run(&http.Client{Transport: handlerTransport{mux}}, &out)
	return out.String(), err
}

// table returns the fields of each line that cmd prints when hl-agentd answers with body.
func table(t *testing.T, cmd listCommand, body string) [][]string {
	t.Helper()
	out, err := output(cmd, http.StatusOK, body)
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for line := range strings.Lines(out) {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

func checkColumns(t *testing.T, rows [][]string, want ...string) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("rows = %q, want %d", rows, len(want))
	}
	for i, row := range rows {
		columns := min(len(row), len(strings.Fields(want[i])))
		if got := strings.Join(row[:columns], " "); got != want[i] {
			t.Errorf("row %d starts with %q, want %q", i, got, want[i])
		}
	}
}

func TestRunsShowCLI(t *testing.T) {
	rows := table(t, runsCommand, `[
		{"label": "issue-12", "agent": "worker", "cli": "agy", "model": "gemini-4-neon-medium", "status": "running"},
		{"label": "issue-11", "agent": "worker", "status": "running"}
	]`)
	checkColumns(t, rows,
		"LABEL AGENT CLI MODEL REPO STATUS",
		"issue-12 worker agy gemini-4-neon-medium - running",
		"issue-11 worker - - - running")
}

func TestAgentsShowEveryCLI(t *testing.T) {
	rows := table(t, agentsCommand, `{"worker": {"clis": [{"image": "a"}, {"image": "b", "cli": "agy", "model": "gemini-3-pro"}]}}`)
	checkColumns(t, rows,
		"AGENT CLI MODEL",
		"worker claude,agy -,gemini-3-pro")
}

func TestAgentsShowRateLimitUse(t *testing.T) {
	rows := table(t, agentsCommand, `{
		"limited": {"clis": [{"image": "a"}], "rateLimitUse": [{"limit": 3, "per": "1h", "used": 2}, {"limit": 10, "per": "24h", "used": 5}]},
		"unlimited": {"clis": [{"image": "a"}], "rateLimitUse": []}
	}`)
	checkColumns(t, rows,
		"AGENT CLI MODEL QUOTA RUNNING",
		"limited claude - 2/3 per 1h, 5/10 per 24h false",
		"unlimited claude - - false")
}

func TestAgentsShowPause(t *testing.T) {
	got, err := output(agentsCommand, http.StatusOK, `{
		"broken": {"clis": [{"image": "a"}], "repos": ["o/r"], "paused": {"until": "2026-12-30T01:30:00+02:00", "reason": "no such image", "failures": 3}},
		"worker": {"clis": [{"image": "a"}], "repos": ["o/r"]}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `AGENT   CLI     MODEL  QUOTA  RUNNING  PAUSED        SCHEDULE  REPOS
broken  claude  -      -      false    until 23:30Z  -         o/r
worker  claude  -      -      false    -             -         o/r

broken is paused until 2026-12-29T23:30:00Z, after 3 run(s) in a row failed before it started. Last: no such image
`
	if got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestListCommandsReportErrorStatus(t *testing.T) {
	for _, cmd := range []listCommand{agentsCommand, runsCommand} {
		t.Run(cmd.pattern, func(t *testing.T) {
			out, err := output(cmd, http.StatusInternalServerError, "broken\n")
			if want := "500 Internal Server Error: broken"; err == nil || err.Error() != want {
				t.Errorf("error = %v, want %q", err, want)
			}
			if out != "" {
				t.Errorf("output = %q, want none", out)
			}
		})
	}
}

func TestListCommandsRejectInvalidJSON(t *testing.T) {
	for _, cmd := range []listCommand{agentsCommand, runsCommand} {
		t.Run(cmd.pattern, func(t *testing.T) {
			out, err := output(cmd, http.StatusOK, "not JSON")
			if err == nil {
				t.Error("error = nil, want a JSON error")
			}
			if out != "" {
				t.Errorf("output = %q, want none", out)
			}
		})
	}
}

// fakeDaemon answers requests that match pattern with status and body, and records what they ask for.
func fakeDaemon[T any](t *testing.T, pattern string, status int, body string) (*http.Client, *[]T) {
	t.Helper()
	var requests []T
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		var req T
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests = append(requests, req)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	return &http.Client{Transport: handlerTransport{mux}}, &requests
}

func TestRunSendsRequestAndPrintsRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		status int
		want   dispatcher.DispatchRequest
	}{
		{"finished", []string{"worker"}, http.StatusOK, dispatcher.DispatchRequest{Agent: "worker"}},
		{
			"started with every option",
			[]string{"worker", "-repo", "acme/site", "-label", "try-1", "-async", "--", "sh", "-c", "echo hi", "-label"},
			http.StatusAccepted,
			dispatcher.DispatchRequest{
				Agent:   "worker",
				Repo:    "acme/site",
				Label:   "try-1",
				Async:   true,
				Command: []string{"sh", "-c", "echo hi", "-label"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requests := fakeDaemon[dispatcher.DispatchRequest](t, "POST /runs", tc.status, `{"label": "try-1"}`+"\n")
			var out strings.Builder
			if err := cmdRun(client, &out, tc.args); err != nil {
				t.Fatal(err)
			}
			if want := []dispatcher.DispatchRequest{tc.want}; !reflect.DeepEqual(*requests, want) {
				t.Errorf("requests = %+v, want %+v", *requests, want)
			}
			if got, want := out.String(), `{"label": "try-1"}`+"\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}

func TestReconcileSendsRequestAndPrintsResult(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		status  int
		body    string
		want    dispatcher.ReconcileRequest
		wantOut string
	}{
		{"finished", []string{"worker"}, http.StatusOK, `{"label": "issue-12"}` + "\n", dispatcher.ReconcileRequest{Agent: "worker"}, `{"label": "issue-12"}` + "\n"},
		{"started", []string{"worker", "-async"}, http.StatusAccepted, `{"label": "issue-12"}` + "\n", dispatcher.ReconcileRequest{Agent: "worker", Async: true}, `{"label": "issue-12"}` + "\n"},
		{"nothing to do", []string{"worker"}, http.StatusNoContent, "", dispatcher.ReconcileRequest{Agent: "worker"}, "no actionable work\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requests := fakeDaemon[dispatcher.ReconcileRequest](t, "POST /reconcile", tc.status, tc.body)
			var out strings.Builder
			if err := cmdReconcile(client, &out, tc.args); err != nil {
				t.Fatal(err)
			}
			if want := []dispatcher.ReconcileRequest{tc.want}; !reflect.DeepEqual(*requests, want) {
				t.Errorf("requests = %+v, want %+v", *requests, want)
			}
			if got := out.String(); got != tc.wantOut {
				t.Errorf("output = %q, want %q", got, tc.wantOut)
			}
		})
	}
}

var startCommands = []struct {
	name    string
	pattern string
	cmd     func(*http.Client, io.Writer, []string) error
}{
	{"run", "POST /runs", cmdRun},
	{"reconcile", "POST /reconcile", cmdReconcile},
}

func TestStartCommandsReportRefusal(t *testing.T) {
	for _, tc := range startCommands {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fakeDaemon[any](t, tc.pattern, http.StatusTooManyRequests, "limit\n")
			var out strings.Builder
			err := tc.cmd(client, &out, []string{"worker"})
			if want := "429 Too Many Requests: limit"; err == nil || err.Error() != want {
				t.Errorf("error = %v, want %q", err, want)
			}
			if out.Len() > 0 {
				t.Errorf("output = %q, want none", out.String())
			}
		})
	}
}

func TestStartCommandsRejectBadArguments(t *testing.T) {
	for _, tc := range startCommands {
		for name, args := range map[string][]string{
			"no agent name":  nil,
			"unknown option": {"worker", "-bogus"},
		} {
			t.Run(tc.name+" with "+name, func(t *testing.T) {
				client, requests := fakeDaemon[any](t, tc.pattern, http.StatusOK, "{}")
				if err := tc.cmd(client, io.Discard, args); err == nil {
					t.Error("error = nil, want one")
				}
				if len(*requests) > 0 {
					t.Errorf("requests = %v, want none", *requests)
				}
			})
		}
	}
}

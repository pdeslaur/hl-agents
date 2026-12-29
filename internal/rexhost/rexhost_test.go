package rexhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/rex"
)

func TestSameApp(t *testing.T) {
	local := []rex.App{{ID: "client:bare"}, {ID: "client:here", Label: "Laptop"}}
	remote := []rex.App{{ID: "client:nameless"}, {ID: "client:phone", Label: "Phone"}, {ID: "client:there", Label: "Laptop"}}
	if id, err := sameApp(local, remote); err != nil || id != "client:there" {
		t.Errorf("sameApp = %q, %v, want client:there", id, err)
	}
	if _, err := sameApp(local, nil); err == nil {
		t.Error("sameApp found an app that isn't connected")
	}
}

// fakeRex writes a rex that logs its calls and runs script, the branches of a case on its arguments.
func fakeRex(t *testing.T, script string) (h Host, calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "rex"), filepath.Join(dir, "calls")
	script = "#!/bin/sh\nlog='" + log + "'\necho \"$*\" >> \"$log\"\ncase \"$*\" in\n" + script + "\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Host{Rex: "hl-agents", Socket: "/run/hl-agentd.sock", RexBin: bin}, func() []string {
		t.Helper()
		got, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(got)), "\n")
	}
}

const newSession = `*" new hl agent "*) echo '{"session_id":"session:1"}' ;;`

// newForward links the local socket to the remote one until it's interrupted, which can happen twice when ctx is canceled.
const newForward = `
*" forward "*)
	for last; do :; done
	sock="${last%%:*}"
	trap 'trap "" INT; echo interrupted >> "$log"; rm "$sock"; kill $!; exit 0' INT
	sleep 60 >/dev/null 2>&1 &
	ln -s "${last#*:}" "$sock"
	wait ;;`

// serveUnix serves handler on a Unix socket and returns its path.
func serveUnix(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	// Not t.TempDir, whose path can be too long for a socket.
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

// checkCleanedUp checks that the run's forward was interrupted, its session killed and its local folder removed.
func checkCleanedUp(t *testing.T, h Host, calls []string) {
	t.Helper()
	if len(calls) < 2 {
		t.Fatalf("calls = %q, want a session and a forward", calls)
	}
	forward := calls[1]
	want := []string{
		"-S hl-agents new hl agent --shell=none --json -- /usr/bin/sleep 900",
		forward,
		"interrupted",
		"-S hl-agents kill session:1",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	sock, hasPrefix := strings.CutPrefix(forward, "-S hl-agents forward new -s session:1 -L ")
	sock, hasSuffix := strings.CutSuffix(sock, ":"+h.Socket)
	if !hasPrefix || !hasSuffix {
		t.Fatalf("second call = %q, want a forward to %s", forward, h.Socket)
	}
	if _, err := os.Stat(filepath.Dir(sock)); !os.IsNotExist(err) {
		t.Errorf("stat the socket's folder = %v, want it removed", err)
	}
}

func TestStartInteractive(t *testing.T) {
	h, calls := fakeRex(t, newSession+newForward)
	h.Socket = serveUnix(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"label":"fix","sessionId":"session:2"}`))
	})
	want := dispatcher.RunRecord{Label: "fix", SessionID: "session:2"}
	if rec, err := h.StartInteractive(t.Context(), dispatcher.InteractiveRequest{Agent: "claude"}); err != nil || rec != want {
		t.Errorf("StartInteractive = %+v, %v, want %+v", rec, err, want)
	}
	checkCleanedUp(t, h, calls())
}

func TestStartInteractiveRequestFails(t *testing.T) {
	h, calls := fakeRex(t, newSession+newForward)
	h.Socket = serveUnix(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "choose a repo", http.StatusBadRequest)
	})
	if _, err := h.StartInteractive(t.Context(), dispatcher.InteractiveRequest{}); err == nil || err.Error() != "choose a repo" {
		t.Errorf("StartInteractive = %v, want %q", err, "choose a repo")
	}
	checkCleanedUp(t, h, calls())
}

func TestStartInteractiveCanceled(t *testing.T) {
	h, calls := fakeRex(t, newSession+newForward)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.Socket = serveUnix(t, func(_ http.ResponseWriter, r *http.Request) {
		// The server notices that the client left only once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	})
	if _, err := h.StartInteractive(ctx, dispatcher.InteractiveRequest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("StartInteractive = %v, want %v", err, context.Canceled)
	}
	checkCleanedUp(t, h, calls())
}

func TestStartInteractiveCleanupFails(t *testing.T) {
	h, calls := fakeRex(t, newSession+newForward+`
*" kill "*) echo "session is stuck" >&2; exit 1 ;;`)
	h.Socket = serveUnix(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := h.StartInteractive(t.Context(), dispatcher.InteractiveRequest{}); err == nil || !strings.Contains(err.Error(), "session is stuck") {
		t.Errorf("StartInteractive = %v, want the error from rex kill", err)
	}
	checkCleanedUp(t, h, calls())
}

func TestForward(t *testing.T) {
	h, calls := fakeRex(t, newSession+newForward)
	h.Socket = serveUnix(t, nil)
	sock, closeForward, err := h.forward(t.Context())
	if err != nil {
		t.Fatalf("forward: %v", err)
	}
	if err := closeForward(); err != nil {
		t.Errorf("closeForward: %v", err)
	}
	want := []string{
		"-S hl-agents new hl agent --shell=none --json -- /usr/bin/sleep 900",
		"-S hl-agents forward new -s session:1 -L " + sock + ":" + h.Socket,
		"interrupted",
		"-S hl-agents kill session:1",
	}
	if got := calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Dir(sock)); !os.IsNotExist(err) {
		t.Errorf("stat the socket's folder = %v, want it removed", err)
	}
}

func TestForwardFails(t *testing.T) {
	const noServer = `exit status 1: no server`
	for _, tt := range []struct {
		name, script, want string
		killed             bool
	}{
		{
			"no server", `*) echo "no server" >&2; exit 1 ;;`,
			"reach the Rex server \"hl-agents\", which must be in `rex hosts`: rex -S hl-agents new hl agent --shell=none --json -- /usr/bin/sleep 900: " + noServer, false,
		},
		{"no session", `*) echo '{}' ;;`, "rex new returned no session: {}\n", false},
		{"not JSON", `*) echo oops ;;`, "rex new returned no session: oops\n", false},
		{"forward exits", newSession + `
*" forward "*) echo "no such socket" >&2; exit 1 ;;`, "rex forward failed: no such socket", true},
	} {
		h, calls := fakeRex(t, tt.script)
		if _, _, err := h.forward(t.Context()); err == nil || err.Error() != tt.want {
			t.Errorf("%s: forward = %v, want %q", tt.name, err, tt.want)
		}
		if got := calls(); slices.Contains(got, "-S hl-agents kill session:1") != tt.killed {
			t.Errorf("%s: calls = %q, want session killed: %t", tt.name, got, tt.killed)
		}
	}
}

const listApp = `*"client ls --json") echo '{"clients":[{"client_id":"client:1","info":{"kind":"app","label":"Laptop"}}]}' ;;`

var showCalls = []string{
	"client ls --json",
	"-S hl-agents client ls --json",
	"-S hl-agents -C client:1 do session.select session_id=session:1",
}

func TestShow(t *testing.T) {
	h, calls := fakeRex(t, listApp)
	if err := h.Show(t.Context(), "session:1"); err != nil {
		t.Errorf("Show: %v", err)
	}
	if got := calls(); !slices.Equal(got, showCalls) {
		t.Errorf("calls = %q, want %q", got, showCalls)
	}
}

func TestShowRemoteControlOff(t *testing.T) {
	h, calls := fakeRex(t, listApp+`
*)
	echo "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General." >&2
	exit 1 ;;`)
	if err := h.Show(t.Context(), "session:1"); !errors.Is(err, ErrRemoteControlOff) {
		t.Errorf("Show = %v, want %v", err, ErrRemoteControlOff)
	}
	if got := calls(); !slices.Equal(got, showCalls) {
		t.Errorf("calls = %q, want %q", got, showCalls)
	}
}

func TestPostInteractive(t *testing.T) {
	// hl-agentd refuses Resume together with Repo or Label, but this server only checks that each one arrives.
	req := dispatcher.InteractiveRequest{Agent: "claude", Repo: "acme/app", Label: "fix", Resume: "old"}
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		want    dispatcher.RunRecord
		wantErr string
	}{
		{
			name: "started", status: http.StatusOK, body: `{"label":"fix","sessionId":"session:1"}`,
			want: dispatcher.RunRecord{Label: "fix", SessionID: "session:1"},
		},
		{
			name: "no endpoint", status: http.StatusNotFound, body: "404 page not found\n",
			wantErr: "hl-agentd on the host doesn't support interactive runs: update it with `hl host apply`",
		},
		{
			name: "unknown agent", status: http.StatusNotFound, body: "unknown agent \"claude\"\n",
			wantErr: `unknown agent "claude"`,
		},
		{
			name: "invalid request", status: http.StatusBadRequest, body: "choose a repo\n",
			wantErr: "choose a repo",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sock := serveUnix(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/interactive" {
					t.Errorf("request = %s %s, want POST /interactive", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Content-Type"); got != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", got)
				}
				var got dispatcher.InteractiveRequest
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != req {
					t.Errorf("request body = %+v, %v, want %+v", got, err, req)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			rec, err := postInteractive(t.Context(), sock, req)
			var gotErr string
			if err != nil {
				gotErr = err.Error()
			}
			if rec != tt.want || gotErr != tt.wantErr {
				t.Errorf("postInteractive = %+v, %q, want %+v, %q", rec, gotErr, tt.want, tt.wantErr)
			}
		})
	}
}

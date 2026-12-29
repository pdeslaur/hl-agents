package rexhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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

func TestForward(t *testing.T) {
	h, calls := fakeRex(t, newSession+`
*" forward "*)
	for last; do :; done
	sock="${last%%:*}"
	trap 'echo interrupted >> "$log"; rm "$sock"; kill $!; exit 0' INT
	sleep 60 >/dev/null 2>&1 &
	touch "$sock"
	wait ;;`)
	sock, closeForward, err := h.forward(t.Context())
	if err != nil {
		t.Fatalf("forward: %v", err)
	}
	if err := closeForward(); err != nil {
		t.Errorf("closeForward: %v", err)
	}
	want := []string{
		"-S hl-agents new hl agent --shell=none --json -- /usr/bin/sleep 900",
		"-S hl-agents forward new -s session:1 -L " + sock + ":/run/hl-agentd.sock",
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

const listApp = `"-S hl-agents client ls --json") echo '{"clients":[{"client_id":"client:there","info":{"kind":"app","label":"Laptop"}}]}' ;;
"client ls --json") echo '{"clients":[{"client_id":"client:here","info":{"kind":"app","label":"Laptop"}}]}' ;;`

var showCalls = []string{
	"client ls --json",
	"-S hl-agents client ls --json",
	"-S hl-agents -C client:there do session.select session_id=session:1",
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

// fakeSelect returns a host whose Rex app answers each session.select with selectErr, given the number of the try.
// tries returns when each one came, counted from now. Unlike fakeRex, it works in a synctest bubble.
func fakeSelect(selectErr func(try int) error) (h Host, tries func() []time.Duration) {
	start := time.Now()
	var at []time.Duration
	h.exec = func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
		if !slices.Contains(args, "session.select") {
			return []byte(`{"clients":[{"client_id":"client:1","info":{"kind":"app","label":"Laptop"}}]}`), 0, nil
		}
		at = append(at, time.Since(start))
		if err := selectErr(len(at)); err != nil {
			return nil, 1, err
		}
		return nil, 0, nil
	}
	return h, func() []time.Duration { return at }
}

func TestShowRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, tries := fakeSelect(func(try int) error {
			if try < 3 {
				return errors.New("no such session")
			}
			return nil
		})
		if err := h.Show(t.Context(), "session:1"); err != nil {
			t.Errorf("Show: %v", err)
		}
		if got, want := tries(), []time.Duration{0, selectWait, 2 * selectWait}; !slices.Equal(got, want) {
			t.Errorf("tries at %v, want %v", got, want)
		}
	})
}

func TestShowGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var last error
		h, tries := fakeSelect(func(try int) error {
			last = fmt.Errorf("failure %d", try)
			return last
		})
		if err := h.Show(t.Context(), "session:1"); err == nil || !errors.Is(err, last) {
			t.Errorf("Show = %v, want the last error, %v", err, last)
		}
		if got := len(tries()); got != 5 {
			t.Errorf("Show tried %d times, want 5", got)
		}
	})
}

func TestShowCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, tries := fakeSelect(func(int) error { return errors.New("no such session") })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- h.Show(ctx, "session:1") }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Show = %v, want %v", err, context.Canceled)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Show returned %v after the cancel, want at once", waited)
		}
		if got := len(tries()); got != 1 {
			t.Errorf("Show tried %d times, want 1", got)
		}
	})
}

func TestPostInteractive(t *testing.T) {
	// Not t.TempDir, whose path can be too long for a socket.
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	status, body := http.StatusOK, `{"label":"fix","sessionId":"session:1"}`
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	rec, err := postInteractive(t.Context(), sock, dispatcher.InteractiveRequest{Agent: "claude"})
	if err != nil || rec.SessionID != "session:1" {
		t.Errorf("postInteractive = %+v, %v", rec, err)
	}
	status, body = http.StatusNotFound, "404 page not found\n"
	if _, err := postInteractive(t.Context(), sock, dispatcher.InteractiveRequest{}); err == nil || !strings.Contains(err.Error(), "update it") {
		t.Errorf("postInteractive to an hl-agentd without the endpoint = %v", err)
	}
	status, body = http.StatusBadRequest, "choose a repo\n"
	if _, err := postInteractive(t.Context(), sock, dispatcher.InteractiveRequest{}); err == nil || !strings.HasSuffix(err.Error(), "choose a repo") {
		t.Errorf("postInteractive = %v", err)
	}
}

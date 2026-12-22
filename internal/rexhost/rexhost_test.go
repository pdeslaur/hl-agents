package rexhost

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

func TestSameApp(t *testing.T) {
	local := `{"clients":[{"client_id":"client:cli","info":{"kind":"cli"}},{"client_id":"client:here","info":{"kind":"app","label":"Laptop"}},{"client_id":"client:bare"}]}`
	remote := `{"clients":[{"client_id":"client:phone","info":{"kind":"app","label":"Phone"}},{"client_id":"client:there","info":{"kind":"app","label":"Laptop"}}]}`
	if id, err := sameApp([]byte(local), []byte(remote)); err != nil || id != "client:there" {
		t.Errorf("sameApp = %q, %v", id, err)
	}
	if _, err := sameApp([]byte(local), []byte(`{"clients":[]}`)); err == nil {
		t.Error("sameApp found an app that isn't connected")
	}
}

func TestShowRemoteControlOff(t *testing.T) {
	dir := t.TempDir()
	rex, calls := filepath.Join(dir, "rex"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
case "$*" in
*"client ls --json")
	echo '{"clients":[{"client_id":"client:1","info":{"kind":"app","label":"Laptop"}}]}' ;;
*)
	echo "$*" >> '` + calls + `'
	echo "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General." >&2
	exit 1 ;;
esac
`
	if err := os.WriteFile(rex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (Host{Rex: "hl-agents", RexBin: rex}).Show(t.Context(), "session:1"); !errors.Is(err, ErrRemoteControlOff) {
		t.Errorf("Show = %v, want %v", err, ErrRemoteControlOff)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-S hl-agents -C client:1 do session.select session_id=session:1\n"; string(got) != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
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

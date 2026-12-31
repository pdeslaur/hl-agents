//go:build integration

package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/rex"
)

// testImage runs as root, so that a script can write to the folders the test mounts.
const testImage = "cgr.dev/chainguard/wolfi-base@sha256:2784fca8e78c1f0625487a63bc01b0c86c5fe66c1f3f67ed6bbed48aa6f16200"

// testLimit ends a stuck test before go test's own timeout, which skips cleanup.
const testLimit = 2 * time.Minute

func TestIntegrationExit(t *testing.T) {
	r, ctx := newRealRunner(t)
	req := realRequest(t, r, "exit 7")

	res, err := r.Run(ctx, req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Exited || res.ExitCode != 7 {
		t.Errorf("result = %+v, want exited with code 7", res)
	}
	checkNoContainer(t, r, req)
}

func TestIntegrationFinish(t *testing.T) {
	r, ctx := newRealRunner(t)
	req := realRequest(t, r, "touch "+FinishGuestFile+"; sleep 300")
	req.FinishDir = mountFinishDir(t, &req)
	req.KeepOpen = time.Second

	res, err := r.Run(ctx, req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Closed {
		t.Errorf("result = %+v, want closed", res)
	}
	checkNoSession(t, r)
	checkNoContainer(t, r, req)
}

func TestIntegrationTimeLimit(t *testing.T) {
	r, ctx := newRealRunner(t)
	req := realRequest(t, r, "touch "+FinishGuestFile+"; sleep 300")
	req.TTL = 20 * time.Second
	started := filepath.Join(mountFinishDir(t, &req), FinishFileName)

	res, err := r.Run(ctx, req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut {
		t.Errorf("result = %+v, want timed out", res)
	}
	if _, err := os.Stat(started); err != nil {
		t.Errorf("the container didn't start within the time limit: %v", err)
	}
	checkNoSession(t, r)
	checkNoContainer(t, r, req)
}

func TestIntegrationNotStarted(t *testing.T) {
	r, ctx := newRealRunner(t)
	req := realRequest(t, r, "exit 0")
	req.Image = "localhost/hl-agents-test/missing"

	res, err := r.Run(ctx, req)
	if !errors.Is(err, ErrNotStarted) {
		t.Errorf("Run error = %v, want ErrNotStarted", err)
	}
	if res.ExitCode != 125 {
		t.Errorf("result = %+v, want Podman's exit code 125", res)
	}
	checkNoContainer(t, r, req)
}

// TestIntegrationLoopback runs itself in the container, where it connects to a server on a random local port.
func TestIntegrationLoopback(t *testing.T) {
	const guestEnv = "HL_TEST_GUEST"
	if os.Getenv(guestEnv) != "" {
		s := httptest.NewServer(http.NotFoundHandler())
		defer s.Close()
		res, err := s.Client().Get(s.URL)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		res.Body.Close()
		return
	}

	r, ctx := newRealRunner(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := realRequest(t, r, "exec /runner.test -test.run='^TestIntegrationLoopback$'")
	req.Mounts = []Mount{{Name: "test binary", HostPath: self, GuestPath: "/runner.test", ReadOnly: true, Relabel: RelabelShared}}
	req.ExtraEnv = map[string]string{guestEnv: "1"}

	res, err := r.Run(ctx, req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Exited || res.ExitCode != 0 {
		t.Errorf("result = %+v, want exited with code 0", res)
	}
}

// newRealRunner returns a runner with a Rex server of its own, and a context for the test's run.
func newRealRunner(t *testing.T) (*RexKrunRunner, context.Context) {
	t.Helper()
	runtime := os.Getenv("HL_TEST_RUNTIME")
	if runtime == "" {
		runtime = "krun"
	}
	r := &RexKrunRunner{
		RexBin:    lookPath(t, "rex"),
		PodmanBin: lookPath(t, "podman"),
		KrunBin:   lookPath(t, runtime),
		EnvDir:    t.TempDir(),
		Poll:      100 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), testLimit)
	t.Cleanup(cancel)
	startRexServer(t, ctx, r)

	// The time limit's test would otherwise spend its limit on the pull.
	if out, err := exec.CommandContext(ctx, r.PodmanBin, "pull", "--quiet", testImage).CombinedOutput(); err != nil {
		t.Fatalf("podman pull: %v: %s", err, out)
	}
	return r, ctx
}

func lookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("the integration tests need %s: %v", name, err)
	}
	return p
}

// startRexServer starts a Rex server that every rex command of the test uses.
func startRexServer(t *testing.T, ctx context.Context, r *RexKrunRunner) {
	t.Helper()
	// t.TempDir can be too long for a socket's path.
	dir, err := os.MkdirTemp("/tmp", "hl-rex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	address := "unix://" + filepath.Join(dir, "rex.sock")
	t.Setenv("REX_SERVER", address)
	t.Setenv("REX_CONFIG", filepath.Join(dir, "no-config"))

	var log bytes.Buffer
	server := exec.Command(r.RexBin, "server", "run", "--listen", address, "--state-dir", filepath.Join(dir, "state"), "--restore=false")
	server.Stdout = &log
	server.Stderr = &log
	// A process that outlives the server would otherwise keep Wait from returning.
	server.WaitDelay = endTimeout
	if err := server.Start(); err != nil {
		t.Fatalf("start the Rex server: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = server.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = server.Process.Signal(syscall.SIGTERM) // may have exited
		select {
		case <-exited:
		case <-time.After(endTimeout):
			t.Error("the Rex server didn't stop, killing it")
			_ = server.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Logf("Rex server's log:\n%s", log.String())
		}
	})

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := (rex.Client{Bin: r.RexBin}).Sessions(ctx)
		if err == nil {
			return
		}
		select {
		case <-ticker.C:
		case <-exited:
			t.Fatal("the Rex server stopped as it started")
		case <-ctx.Done():
			t.Fatalf("the Rex server didn't start: %v", err)
		}
	}
}

// realRequest returns a request that runs script in a container that's removed when the test ends.
func realRequest(t *testing.T, r *RexKrunRunner, script string) RunRequest {
	t.Helper()
	// hl-agentd removes the containers named hl-agents_* that it doesn't know.
	name := "hl-test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), endTimeout)
		defer cancel()
		if err := r.RemoveContainer(ctx, name); err != nil {
			t.Errorf("remove container %s: %v", name, err)
		}
	})
	return RunRequest{
		Label:   name,
		Image:   testImage,
		Command: []string{"sh", "-c", script},
		TTL:     time.Minute,
		// Rex can otherwise forget a command that fails at once before rex wait asks for its exit code.
		KeepOpen:      time.Minute,
		ContainerName: name,
	}
}

// mountFinishDir returns the folder's path on the host.
func mountFinishDir(t *testing.T, req *RunRequest) string {
	t.Helper()
	dir := t.TempDir()
	req.Mounts = append(req.Mounts, Mount{Name: "finish folder", HostPath: dir, GuestPath: FinishGuestDir, Relabel: RelabelPrivate})
	return dir
}

func checkNoSession(t *testing.T, r *RexKrunRunner) {
	t.Helper()
	sessions, err := (rex.Client{Bin: r.RexBin}).Sessions(t.Context())
	if err != nil {
		t.Errorf("list sessions: %v", err)
	}
	if len(sessions) > 0 {
		t.Errorf("sessions left = %v, want none", sessions)
	}
}

func checkNoContainer(t *testing.T, r *RexKrunRunner, req RunRequest) {
	t.Helper()
	containers, err := r.Containers(t.Context())
	if err != nil {
		t.Errorf("list containers: %v", err)
	}
	if slices.Contains(containers, req.ContainerName) {
		t.Errorf("container %s is left, want it removed", req.ContainerName)
	}
}

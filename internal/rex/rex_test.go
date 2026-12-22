package rex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCommands(t *testing.T) {
	for _, tt := range []struct {
		name   string
		client Client
		call   func(context.Context, Client) error
		want   []string
	}{
		{"new", Client{Bin: "/bin/rex"}, func(ctx context.Context, c Client) error {
			_, err := c.New(ctx, "a b", "", false, "sleep", "1")
			return err
		}, []string{"/bin/rex", "new", "a b", "--shell=none", "--json", "--", "sleep", "1"}},
		{"new, kept open", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.New(ctx, "a", "", true, "sleep", "1")
			return err
		}, []string{"rex", "new", "a", "--shell=none", "--json", "--keep-open", "--", "sleep", "1"}},
		{"new, with a named window", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.New(ctx, "a", "w", false, "sleep", "1")
			return err
		}, []string{"rex", "new", "a", "--shell=none", "--json", "--window", "w", "--", "sleep", "1"}},
		{"new window", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.NewWindow(ctx, "session:1", "w", true, "sleep", "1")
			return err
		}, []string{"rex", "window", "new", "w", "-s", "session:1", "--shell=none", "--focus=false", "--json", "--keep-open", "--", "sleep", "1"}},
		{"windows", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.Windows(ctx, "session:1")
			return err
		}, []string{"rex", "window", "ls", "-s", "session:1", "--json"}},
		{"close window", Client{}, func(ctx context.Context, c Client) error {
			return c.CloseWindow(ctx, "session:1", "window:1")
		}, []string{"rex", "window", "close", "-s", "session:1", "window:1"}},
		{"wait", Client{}, func(ctx context.Context, c Client) error {
			return c.Wait(ctx, "block:1", 0)
		}, []string{"rex", "wait", "--json", "block:1"}},
		{"wait with a limit", Client{}, func(ctx context.Context, c Client) error {
			return c.Wait(ctx, "block:1", time.Minute)
		}, []string{"rex", "wait", "--json", "--for", "1m0s", "block:1"}},
		{"sessions", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.Sessions(ctx)
			return err
		}, []string{"rex", "ls", "--json"}},
		{"server started", Client{}, func(ctx context.Context, c Client) error {
			_, err := c.ServerStarted(ctx)
			return err
		}, []string{"rex", "server", "status", "--json"}},
		{"kill on a host", Client{Host: "lab"}, func(ctx context.Context, c Client) error {
			return c.Kill(ctx, "session:1")
		}, []string{"rex", "-S", "lab", "kill", "session:1"}},
	} {
		var got []string
		tt.client.Exec = func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			got = append([]string{name}, args...)
			return []byte("{}"), 0, nil
		}
		if err := tt.call(t.Context(), tt.client); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: ran %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestApps(t *testing.T) {
	c := Client{Exec: func(context.Context, string, ...string) ([]byte, int, error) {
		return []byte(`{"clients":[{"client_id":"client:cli","info":{"kind":"cli"}},{"client_id":"client:here","info":{"kind":"app","label":"Laptop"}},{"client_id":"client:bare"}]}`), 0, nil
	}}
	want := []App{{ID: "client:here", Label: "Laptop"}}
	if got, err := c.Apps(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Errorf("Apps = %v, %v, want %v", got, err, want)
	}
}

func TestWaitFails(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		code         int
		notFound     bool
		exited       bool
		want         string
	}{
		{"process fails", `echo '{"exit_code":125}'; echo " failed " >&2; exit 125`, 125, false, true, "rex wait --json block:1: exit status 125: failed"},
		{"process exits with 3", `echo '{"exit_code":3}'; exit 3`, 3, false, true, "rex wait --json block:1: exit status 3: "},
		{"block is gone", `exit 3`, 3, true, false, "rex wait --json block:1: exit status 3: "},
		{"wait times out", `echo "timed out" >&2; exit 1`, 1, false, false, "rex wait --json block:1: exit status 1: timed out"},
	} {
		bin := filepath.Join(t.TempDir(), "rex")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := Client{Bin: bin}.Wait(t.Context(), "block:1", 0)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%s: Wait = %v, want %q", tt.name, err, tt.want)
		}
		if got := ExitCode(err); got != tt.code {
			t.Errorf("%s: ExitCode = %d, want %d", tt.name, got, tt.code)
		}
		if got := errors.Is(err, ErrNotFound); got != tt.notFound {
			t.Errorf("%s: is ErrNotFound = %t, want %t", tt.name, got, tt.notFound)
		}
		if got := Exited(err); got != tt.exited {
			t.Errorf("%s: Exited = %t, want %t", tt.name, got, tt.exited)
		}
	}
}

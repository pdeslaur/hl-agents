package agent

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/rexhost"
)

type fakeHost struct {
	rec      dispatcher.RunRecord
	startErr error
	showErr  error
	req      dispatcher.InteractiveRequest
	shown    string
}

func (h *fakeHost) StartInteractive(_ context.Context, req dispatcher.InteractiveRequest) (dispatcher.RunRecord, error) {
	h.req = req
	return h.rec, h.startErr
}

func (h *fakeHost) Show(_ context.Context, id string) error {
	h.shown = id
	return h.showErr
}

func TestRunAgent(t *testing.T) {
	open := dispatcher.RunRecord{Agent: "claude", Label: "fix", Repo: "example/app", SessionID: "session:1"}
	for _, tc := range []struct {
		name    string
		host    fakeHost
		wantOut string
		wantErr string
	}{
		{"opened", fakeHost{rec: open}, "hl agent run claude --resume fix", ""},
		{"not shown", fakeHost{rec: open, showErr: errors.New("no app")}, "Open the session fix in Rex yourself: no app", ""},
		{"remote control off", fakeHost{rec: open, showErr: rexhost.ErrRemoteControlOff}, `fix is open in Rex, on example/app. Type /exit there to stop it.
Resume it with: hl agent run claude --resume fix
Select it in the Rex app.
`, ""},
		{"refused", fakeHost{startErr: errors.New("choose a repo")}, "", "choose a repo"},
		{"not started", fakeHost{rec: dispatcher.RunRecord{Status: "failed", Error: "no token"}}, "", "no token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := runAgent(t.Context(), &tc.host, dispatcher.InteractiveRequest{}, &out)
			if tc.wantErr == "" && (err != nil || tc.host.shown != "session:1") {
				t.Errorf("err = %v, shown = %q", err, tc.host.shown)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("output = %q, want %q", out.String(), tc.wantOut)
			}
		})
	}
}

func TestRunRefusesFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"no agent", []string{}, "accepts 1 arg(s), received 0"},
		{"resume and repo", []string{"claude", "--resume", "x", "--repo", "app"}, "[resume repo]"},
		{"resume and label", []string{"claude", "--resume", "x", "--label", "y"}, "[resume label]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRunCmd(func(rexhost.Host) agentHost {
				t.Fatalf("run %v was accepted, want an error with %q", tc.args, tc.wantErr)
				return nil
			})
			cmd.SetArgs(tc.args)
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("run %v: err = %v, want %q", tc.args, err, tc.wantErr)
			}
		})
	}
}

func TestRunSendsRequest(t *testing.T) {
	t.Setenv("HL_AGENTS_REX_HOST", "lab")
	t.Setenv("HL_AGENTD_SOCK", "/run/test.sock")
	for _, tc := range []struct {
		name string
		args []string
		want dispatcher.InteractiveRequest
	}{
		{"new session", []string{"claude", "--repo", "app", "--label", "fix"}, dispatcher.InteractiveRequest{Agent: "claude", Repo: "app", Label: "fix"}},
		{"resumed session", []string{"claude", "--resume", "fix"}, dispatcher.InteractiveRequest{Agent: "claude", Resume: "fix"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeHost{rec: dispatcher.RunRecord{SessionID: "session:1"}}
			var gotHost rexhost.Host
			cmd := newRunCmd(func(h rexhost.Host) agentHost {
				gotHost = h
				return fake
			})
			cmd.SetArgs(tc.args)
			cmd.SetOut(io.Discard)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("run %v: %v", tc.args, err)
			}
			if gotHost.Rex != "lab" || gotHost.Socket != "/run/test.sock" {
				t.Errorf("host = %q, socket = %q, want lab and /run/test.sock", gotHost.Rex, gotHost.Socket)
			}
			if fake.req != tc.want {
				t.Errorf("request = %+v, want %+v", fake.req, tc.want)
			}
		})
	}
}

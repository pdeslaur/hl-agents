package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/rexhost"
)

type fakeHost struct {
	rec      dispatcher.RunRecord
	startErr error
	showErr  error
	shown    string
}

func (h *fakeHost) StartInteractive(context.Context, dispatcher.InteractiveRequest) (dispatcher.RunRecord, error) {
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

func TestRunFlags(t *testing.T) {
	for _, args := range [][]string{{}, {"claude", "--resume", "x", "--repo", "app"}, {"claude", "--resume", "x", "--label", "y"}} {
		cmd := runCmd()
		cmd.SetArgs(args)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Errorf("run %v was accepted", args)
		}
	}
}

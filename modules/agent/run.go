package agent

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/sethvargo/go-envconfig/v2"
	"github.com/spf13/cobra"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/rexhost"
)

// runConfig is where `hl agent run` finds hl-agentd.
type runConfig struct {
	// RexHost is the agents' Rex server, a label in `rex hosts`.
	RexHost string `env:"HL_AGENTS_REX_HOST, default=hl-agents"`
	Socket  string `env:"HL_AGENTD_SOCK, default=/var/lib/hl-agents/hl-agentd.sock"`
}

type agentHost interface {
	StartInteractive(ctx context.Context, req dispatcher.InteractiveRequest) (dispatcher.RunRecord, error)
	Show(ctx context.Context, sessionID string) error
}

func commands() []*cobra.Command {
	return []*cobra.Command{runCmd()}
}

func runCmd() *cobra.Command {
	return newRunCmd(func(h rexhost.Host) agentHost { return h })
}

// newRunCmd takes connect so that tests never run rex.
func newRunCmd(connect func(rexhost.Host) agentHost) *cobra.Command {
	var repo, label, resume string
	cmd := &cobra.Command{
		Use:   "run <name>",
		Short: "Work with an agent in a microVM, in a Rex session",
		Long: `Start an agent in a microVM with a clone of a repository, and open its session
in Rex. Type /exit in the session to stop it.

The clone and the conversation are kept for 7 days after you last used them.
Use --resume with the session's label to go on where you left off.`,
		Example: `  hl agent run claude --repo app
  hl agent run claude --resume claude-1797729120`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var cfg runConfig
			if err := envconfig.Process(cmd.Context(), &cfg); err != nil {
				return err
			}
			req := dispatcher.InteractiveRequest{Agent: args[0], Repo: repo, Label: label, Resume: resume}
			host := connect(rexhost.Host{Rex: cfg.RexHost, Socket: cfg.Socket})
			return runAgent(cmd.Context(), host, req, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository to clone, with or without its owner; optional if the agent has only one")
	cmd.Flags().StringVar(&label, "label", "", "name the session and its branch, agent/<label>")
	cmd.Flags().StringVar(&resume, "resume", "", "go back to the session with this label")
	cmd.MarkFlagsMutuallyExclusive("resume", "repo")
	cmd.MarkFlagsMutuallyExclusive("resume", "label")
	return cmd
}

func runAgent(ctx context.Context, h agentHost, req dispatcher.InteractiveRequest, out io.Writer) error {
	rec, err := h.StartInteractive(ctx, req)
	if err != nil {
		return err
	}
	if rec.SessionID == "" {
		if rec.Error == "" {
			return errors.New("the session didn't open")
		}
		return errors.New(rec.Error)
	}
	fmt.Fprintf(out, "%s is open in Rex, on %s. Type /exit there to stop it.\n", rec.Label, rec.Repo)
	fmt.Fprintf(out, "Resume it with: hl agent run %s --resume %s\n", rec.Agent, rec.Label)
	err = h.Show(ctx, rec.SessionID)
	if errors.Is(err, rexhost.ErrRemoteControlOff) {
		fmt.Fprintln(out, "Select it in the Rex app.")
	} else if err != nil {
		fmt.Fprintf(out, "Open the session %s in Rex yourself: %v\n", rec.Label, err)
	}
	return nil
}

package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

// afterTimeout bounds what a trigger does once a run has ended.
const afterTimeout = time.Minute

// afterRun tells p's trigger that the run ended.
func (s *Server) afterRun(ctx context.Context, p *preparedRun, result reconcile.Result, exitCode int) {
	callAfter(ctx, p.hooks, reconcile.End{Result: result, GuestToken: p.guestToken, ExitCode: exitCode})
}

// callAfter calls hooks.After, also when ctx is already done. Nil hooks are
// ignored.
func callAfter(ctx context.Context, hooks reconcile.Hooks, end reconcile.End) {
	if hooks == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterTimeout)
	defer cancel()
	hooks.After(ctx, end)
}

// saveHooks returns a savedWait with only the state of hooks, or nil without
// hooks.
func saveHooks(hooks reconcile.Hooks) (*savedWait, error) {
	if hooks == nil {
		return nil, nil
	}
	state, err := json.Marshal(hooks.State())
	if err != nil {
		return nil, fmt.Errorf("save the trigger's state: %w", err)
	}
	return &savedWait{Hooks: state}, nil
}

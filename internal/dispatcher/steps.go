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
func (s *Server) afterRun(ctx context.Context, p *preparedRun, result reconcile.Result) {
	callAfter(ctx, p.steps, reconcile.End{Result: result, GuestToken: p.guestToken})
}

// callAfter calls steps.After, also when ctx is already done. Nil steps are
// ignored.
func callAfter(ctx context.Context, steps reconcile.Steps, end reconcile.End) {
	if steps == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterTimeout)
	defer cancel()
	steps.After(ctx, end)
}

// saveSteps returns a savedWait with only the state of steps, or nil without
// steps.
func saveSteps(steps reconcile.Steps) (*savedWait, error) {
	if steps == nil {
		return nil, nil
	}
	state, err := json.Marshal(steps.State())
	if err != nil {
		return nil, fmt.Errorf("save the trigger's state: %w", err)
	}
	return &savedWait{Steps: state}, nil
}

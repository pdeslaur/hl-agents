package dispatcher

import (
	"context"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestUpdateAgentsReconcilesSchedulers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := &Server{
		Config: fleet.Config{
			Agents: map[string]fleet.Agent{
				"a": {Image: "img", Schedule: "1h"},
			},
		},
	}
	srv.StartScheduler(ctx)

	srv.mu.Lock()
	if got := len(srv.schedulers); got != 1 || srv.schedulers["a"].interval != time.Hour {
		srv.mu.Unlock()
		t.Fatalf("initial schedulers = %+v", srv.schedulers)
	}
	srv.mu.Unlock()

	// Update: change a's schedule, add scheduled b, add unscheduled c.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{
		"a": {Image: "img", Schedule: "30m"},
		"b": {Image: "img", Schedule: "2h"},
		"c": {Image: "img"},
	})

	srv.mu.Lock()
	if len(srv.schedulers) != 2 || srv.schedulers["a"].interval != 30*time.Minute || srv.schedulers["b"].interval != 2*time.Hour {
		srv.mu.Unlock()
		t.Fatalf("updated schedulers = %+v", srv.schedulers)
	}
	srv.mu.Unlock()

	// Remove a and b: all schedulers stop, c stays present.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{
		"c": {Image: "img"},
	})

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.schedulers) != 0 {
		t.Fatalf("schedulers after removal = %+v, want empty", srv.schedulers)
	}
	if _, ok := srv.Config.Agents["c"]; !ok || len(srv.Config.Agents) != 1 {
		t.Fatalf("agents after removal = %+v", srv.Config.Agents)
	}
}

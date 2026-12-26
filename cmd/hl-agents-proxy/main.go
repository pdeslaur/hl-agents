// Command hl-agents-proxy runs the egress proxy between the agent microVM network and the internet.
package main

import (
	"context"
	"errors"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/sethvargo/go-envconfig/v2"

	"github.com/pdeslaur/hl-agents/internal/proxy"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type envConfig struct {
	ProxyAddr   string `env:"PROXY_ADDR,default=:3128"`
	FleetConfig string `env:"FLEET_CONFIG"`
}

// reloadInterval matches hl-agentd's.
const reloadInterval = 5 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log := clog.FromContext(ctx)
	var env envConfig
	envconfig.MustProcess(ctx, &env)

	h := proxy.NewHandler(proxy.Policy{})
	if env.FleetConfig != "" {
		w := &policyWatcher{fleetPath: env.FleetConfig, handler: h}
		if err := w.reload(); err != nil {
			log.Fatalf("load fleet config: %v", err)
		}
		go w.run(ctx, reloadInterval)
	}

	srv := &http.Server{
		Addr:              env.ProxyAddr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("starting hl-agents-proxy", "addr", env.ProxyAddr, "agent_policies", len(h.Policy().AgentPolicies))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down hl-agents-proxy")
	case err := <-errCh:
		log.Fatalf("proxy server error: %v", err)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

type policyWatcher struct {
	fleetPath string
	handler   *proxy.Handler
	lastFP    string
}

// run polls the config files until ctx is done. A failed reload keeps the last valid policy.
func (w *policyWatcher) run(ctx context.Context, interval time.Duration) {
	log := clog.FromContext(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if fleet.ConfigFingerprint(w.fleetPath) == w.lastFP {
				continue
			}
			if err := w.reload(); err != nil {
				log.Error("reload proxy policy failed", "err", err)
				continue
			}
			log.Info("reloaded proxy policy", "agent_policies", len(w.handler.Policy().AgentPolicies))
		}
	}
}

func (w *policyWatcher) reload() error {
	fp := fleet.ConfigFingerprint(w.fleetPath)
	cfg, err := fleet.LoadConfig(w.fleetPath)
	if err != nil {
		return err
	}
	w.lastFP = fp
	pol := w.handler.Policy()
	pol.AgentPolicies = agentPolicies(cfg)
	w.handler.SetPolicy(pol)
	return nil
}

func agentPolicies(cfg fleet.Config) map[string][]string {
	out := make(map[string][]string, len(cfg.Agents))
	// An hl-agentd older than this proxy still runs the outdated agents.
	for _, agents := range []map[string]fleet.Agent{cfg.Agents, cfg.Outdated} {
		for name, a := range agents {
			if len(a.AllowHosts) > 0 {
				out[name] = a.AllowHosts
			}
		}
	}
	for name, a := range cfg.Skipped {
		if len(a.AllowHosts) > 0 {
			out[name] = a.AllowHosts
		}
	}
	return out
}

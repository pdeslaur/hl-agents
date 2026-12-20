// Command hl-agents-proxy runs the containerized HTTP/CONNECT egress proxy
// bridging the internal agent microVM network to public internet destinations.
package main

import (
	"context"
	"errors"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/sethvargo/go-envconfig"

	"github.com/pdeslaur/hl-agents/internal/proxy"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type envConfig struct {
	ProxyAddr   string `env:"PROXY_ADDR,default=:3128"`
	FleetConfig string `env:"FLEET_CONFIG"`
}

// reloadInterval is how often the proxy polls fleet.json and
// config/agents/*.json for changes, matching hl-agentd.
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

// policyWatcher keeps the handler's per-agent allowHosts in step with
// fleet.json and config/agents/*.json.
type policyWatcher struct {
	fleetPath string
	handler   *proxy.Handler
	lastFP    string
}

// run polls the config files until ctx is done. A failed reload keeps the
// last valid policy and is retried on the next change.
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

// reload loads the merged config and installs its policy. On error the
// handler's policy is left unchanged.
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
	for name, a := range cfg.Agents {
		if len(a.AllowHosts) > 0 {
			out[name] = a.AllowHosts
		}
	}
	return out
}

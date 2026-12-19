// Command hl-agents-proxy runs the containerized HTTP/CONNECT egress proxy
// bridging the internal agent microVM network to public internet destinations.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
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

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log := clog.FromContext(ctx)
	var env envConfig
	envconfig.MustProcess(ctx, &env)

	pol := proxy.Policy{}
	if env.FleetConfig != "" {
		raw, err := os.ReadFile(env.FleetConfig)
		if err != nil {
			log.Fatalf("read fleet config %s: %v", env.FleetConfig, err)
		}
		var cfg fleet.Config
		if err := json.Unmarshal(raw, &cfg); err != nil {
			log.Fatalf("parse fleet config %s: %v", env.FleetConfig, err)
		}
		pol.AgentPolicies = make(map[string][]string, len(cfg.Agents))
		for name, a := range cfg.Agents {
			if len(a.AllowHosts) > 0 {
				pol.AgentPolicies[name] = a.AllowHosts
			}
		}
	}

	srv := &http.Server{
		Addr:              env.ProxyAddr,
		Handler:           proxy.NewHandler(pol),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("starting hl-agents-proxy", "addr", env.ProxyAddr, "agent_policies", len(pol.AgentPolicies))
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

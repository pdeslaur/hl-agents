// Command hl-agentd dispatches ephemeral krun microVM sessions inside the
// local Rex Server.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/sethvargo/go-envconfig"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type envConfig struct {
	FleetConfig  string `env:"FLEET_CONFIG,required"`
	RexBin       string `env:"REX_BIN,default=/usr/local/bin/rex"`
	PodmanBin    string `env:"PODMAN_BIN,default=/usr/bin/podman"`
	KrunBin      string `env:"KRUN_BIN,default=/usr/bin/krun"`
	GitBin       string `env:"GIT_BIN,default=/usr/bin/git"`
	ProxyHost    string `env:"PROXY_HOST,default=hl-agents-proxy"`
	ProxyURL     string `env:"PROXY_URL"`
	APISock      string `env:"API_SOCK,default=/tmp/hl-agentd.sock"`
	SPIFFESocket string `env:"SPIFFE_ENDPOINT_SOCKET"`
	OctoSTSURL   string `env:"OCTO_STS_URL,default=https://octo-sts.dev"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log := clog.FromContext(ctx)
	var env envConfig
	envconfig.MustProcess(ctx, &env)

	cfg, err := fleet.LoadConfig(env.FleetConfig)
	if err != nil {
		log.Fatalf("%v", err)
	}

	stateDir := cfg.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(filepath.Dir(env.FleetConfig), "state")
	}
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		log.Fatalf("open quota store: %v", err)
	}

	var ghAuth githubauth.Minter
	if env.SPIFFESocket != "" {
		ghAuth = &githubauth.SPIREMinter{
			Socket: env.SPIFFESocket,
			STSURL: env.OctoSTSURL,
		}
	}

	srv := &dispatcher.Server{
		Config: cfg,
		Runner: &runner.RexKrunRunner{
			RexBin:    env.RexBin,
			PodmanBin: env.PodmanBin,
			KrunBin:   env.KrunBin,
		},
		Quotas: qs,
		Worktrees: &worktree.Manager{
			Root:   cfg.WorkDir,
			GitBin: env.GitBin,
		},
		GitHubAuth: ghAuth,
		ProxyHost:  env.ProxyHost,
		ProxyURL:   env.ProxyURL,
	}
	srv.StartScheduler(ctx)
	go watchConfig(ctx, env.FleetConfig, srv)

	_ = os.Remove(env.APISock)
	if err := os.MkdirAll(filepath.Dir(env.APISock), 0o750); err != nil {
		log.Fatalf("create api socket dir: %v", err)
	}
	ln, err := net.Listen("unix", env.APISock)
	if err != nil {
		log.Fatalf("listen %s: %v", env.APISock, err)
	}
	defer os.Remove(env.APISock)

	apiSrv := &http.Server{
		Handler:           srv.Handler(ctx),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("starting dispatcher api", "sock", env.APISock, "agents", len(cfg.Agents))
		if err := apiSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down hl-agentd")
	case err := <-errCh:
		log.Errorf("server error: %v", err)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = apiSrv.Shutdown(shutCtx)
}

// watchConfig reloads agent definitions immediately on SIGHUP (triggered by
// `hl agent apply`) and also polls fleet.json + config/agents/*.json so file
// removals (e.g. `hl agent remove`) take effect without restarting hl-agentd.
func watchConfig(ctx context.Context, fleetPath string, srv *dispatcher.Server) {
	log := clog.FromContext(ctx)
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)

	lastFP := configFingerprint(fleetPath)
	reload := func(force bool) {
		fp := configFingerprint(fleetPath)
		if !force && fp == lastFP {
			return
		}
		cfg, err := fleet.LoadConfig(fleetPath)
		if err != nil {
			log.Error("reload agent config failed", "err", err)
			return
		}
		lastFP = fp
		srv.UpdateAgents(ctx, cfg.Agents)
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sighup:
			reload(true)
		case <-ticker.C:
			reload(false)
		}
	}
}

func configFingerprint(fleetPath string) string {
	var parts []string
	if fi, err := os.Stat(fleetPath); err == nil {
		parts = append(parts, fmt.Sprintf("fleet:%d:%d", fi.Size(), fi.ModTime().UnixNano()))
	}
	agentsDir := filepath.Join(filepath.Dir(fleetPath), "agents")
	entries, err := os.ReadDir(agentsDir)
	if err == nil {
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if fi, err := os.Stat(filepath.Join(agentsDir, name)); err == nil {
				parts = append(parts, fmt.Sprintf("%s:%d:%d", name, fi.Size(), fi.ModTime().UnixNano()))
			}
		}
	}
	return strings.Join(parts, "|")
}

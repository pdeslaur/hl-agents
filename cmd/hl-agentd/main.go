// Command hl-agentd dispatches ephemeral krun microVM sessions inside the local Rex Server.
//
// In a microVM, `hl-agentd mcp <tool>...` serves the agent's MCP tools over stdio.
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
	"syscall"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/sethvargo/go-envconfig/v2"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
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
	EventsSock   string `env:"EVENTS_SOCK"`
	SPIFFESocket string `env:"SPIFFE_ENDPOINT_SOCKET"`
	SPIFFEIDPath string `env:"SPIFFE_ID_PATH"`
	AdminSocket  string `env:"SPIRE_ADMIN_SOCKET"`
	OctoSTSURL   string `env:"OCTO_STS_URL,default=https://octo-sts.dev"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == tool.Subcommand {
		serveTools(os.Args[2:])
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log := clog.FromContext(ctx)
	var env envConfig
	envconfig.MustProcess(ctx, &env)

	cfg, err := loadConfig(ctx, env.FleetConfig)
	if err != nil {
		log.Fatalf("%v", err)
	}

	stateDir := cfg.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(filepath.Dir(env.FleetConfig), "state")
		cfg.StateDir = stateDir
	}
	qs, err := quota.Open(filepath.Join(stateDir, "quota.json"))
	if err != nil {
		log.Fatalf("open quota store: %v", err)
	}

	questions, err := githubissues.OpenQuestions(githubissues.QuestionsFile(stateDir))
	if err != nil {
		log.Fatalf("open question store: %v", err)
	}

	queue, err := workqueue.Open(filepath.Join(stateDir, "workqueue.json"))
	if err != nil {
		log.Fatalf("open work queue: %v", err)
	}
	pollInterval, err := cfg.Sources.GitHubPollInterval()
	if err != nil {
		log.Fatalf("%v", err)
	}

	// The binary is mounted in the guest to serve the MCP tools there, and hl-agentctl is installed next to it.
	toolBinary, err := os.Executable()
	if err == nil {
		toolBinary, err = filepath.EvalSymlinks(toolBinary)
	}
	if err != nil {
		log.Warn("questions, reviews, audits that file issues and Overview tabs are off: can't find the hl-agentd binary", "err", err)
		toolBinary = ""
	}

	var ghAuth githubauth.Minter
	if env.SPIFFESocket != "" {
		minter := &githubauth.SPIREMinter{
			Socket: env.SPIFFESocket,
			IDPath: env.SPIFFEIDPath,
			STSURL: env.OctoSTSURL,
		}
		if env.AdminSocket != "" {
			minter.AgentSVIDs = &githubauth.AgentSVIDs{Socket: env.AdminSocket}
		}
		ghAuth = minter
	}

	rexRunner := &runner.RexKrunRunner{
		RexBin:     env.RexBin,
		PodmanBin:  env.PodmanBin,
		KrunBin:    env.KrunBin,
		EnvDir:     dispatcher.EnvDir(stateDir),
		GroupsFile: filepath.Join(stateDir, "sessions.json"),
	}
	if toolBinary != "" {
		rexRunner.Overview = overviewCommand(filepath.Dir(toolBinary), env.APISock)
	}
	srv := &dispatcher.Server{
		Config:      cfg,
		Runner:      rexRunner,
		SessionOpen: rexRunner.SessionOpen,

		SessionAlive: rexRunner.SessionAlive,
		WaitRun:      rexRunner.Wait,

		TabOpen:         rexRunner.TabOpen,
		CloseTab:        rexRunner.CloseTab,
		RemoveContainer: rexRunner.RemoveContainer,
		Containers:      rexRunner.Containers,

		OpenGroups: rexRunner.OpenGroups,
		CloseGroup: rexRunner.CloseGroup,

		Quotas: qs,
		Worktrees: &worktree.Manager{
			Root:   cfg.WorkDir,
			GitBin: env.GitBin,
		},
		GitHubAuth: ghAuth,
		ProxyHost:  env.ProxyHost,
		ProxyURL:   env.ProxyURL,
		Questions:  questions,
		ToolBinary: toolBinary,
	}
	// Before anything can start a run.
	srv.RestoreRuns(ctx)
	srv.StartRunCheck(ctx)
	srv.StartGroupCloser(ctx)
	srv.StartScheduler(ctx)
	go srv.RunQueue(ctx, queue, pollInterval)
	srv.StartTranscriptPruner(ctx)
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

	errCh := make(chan error, 2)
	go func() {
		log.Info("starting dispatcher api", "sock", env.APISock, "agents", len(cfg.Agents))
		if err := apiSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	if env.EventsSock != "" {
		eventLn, err := listenEvents(env.EventsSock)
		if err != nil {
			log.Fatalf("%v", err)
		}
		eventSrv := newEventServer(srv.EventHandler())
		defer eventSrv.Close()
		go func() {
			log.Info("accepting events", "sock", env.EventsSock)
			if err := eventSrv.Serve(eventLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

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

// listenEvents listens on a socket that any user can connect to: the folder's permissions decide who can reach it.
func listenEvents(sock string) (net.Listener, error) {
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("listen for events on %s: %w", sock, err)
	}
	if err := os.Chmod(sock, 0o666); err != nil {
		ln.Close()
		return nil, fmt.Errorf("open the event socket to other users: %w", err)
	}
	return ln, nil
}

func newEventServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadTimeout: 10 * time.Second}
}

// overviewCommand returns the function that builds the command to watch a group's runs, with the hl-agentctl in binDir.
func overviewCommand(binDir, sock string) func(key string) []string {
	return func(key string) []string {
		return []string{filepath.Join(binDir, "hl-agentctl"), "-sock", sock, "watch", key}
	}
}

// serveTools serves the tools called names, in the guest. It reads no config.
func serveTools(names []string) {
	if err := mcptools.Serve(context.Background(), names); err != nil {
		fmt.Fprintf(os.Stderr, "hl-agentd mcp: %v\n", err)
		os.Exit(1)
	}
}

// loadConfig is fleet.LoadConfig, and logs the agents that won't run.
func loadConfig(ctx context.Context, fleetPath string) (fleet.Config, error) {
	cfg, err := fleet.LoadConfig(fleetPath)
	for name, a := range cfg.Skipped {
		clog.FromContext(ctx).Error("not running agent: can't read its settings, apply it again", "agent", name, "err", a.Err)
	}
	for name := range cfg.Outdated {
		clog.FromContext(ctx).Error("not running agent: its config is outdated, apply it again", "agent", name)
	}
	return cfg, err
}

// watchConfig reloads the agents on SIGHUP, which `hl agent apply` sends. It also polls the config, so that removals
// such as `hl agent remove` take effect without a restart.
func watchConfig(ctx context.Context, fleetPath string, srv *dispatcher.Server) {
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)
	watchConfigCh(ctx, fleetPath, srv, sighup)
}

func watchConfigCh(ctx context.Context, fleetPath string, srv *dispatcher.Server, reloadCh <-chan os.Signal) {
	log := clog.FromContext(ctx)
	lastFP := fleet.ConfigFingerprint(fleetPath)
	reload := func(force bool) {
		fp := fleet.ConfigFingerprint(fleetPath)
		if !force && fp == lastFP {
			return
		}
		cfg, err := loadConfig(ctx, fleetPath)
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
		case <-reloadCh:
			reload(true)
		case <-ticker.C:
			reload(false)
		}
	}
}

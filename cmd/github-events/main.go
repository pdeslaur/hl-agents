// Command github-events checks GitHub's webhook deliveries, and sends which item changed as CloudEvents.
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

	"github.com/pdeslaur/hl-agents/internal/githubevents"
)

type envConfig struct {
	ListenAddr    string   `env:"LISTEN_ADDR,default=:8080"`
	WebhookSecret string   `env:"WEBHOOK_SECRET,required"`
	EventsURL     string   `env:"EVENTS_URL,required"`
	AllowedRepos  []string `env:"ALLOWED_REPOS"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log := clog.FromContext(ctx)
	var env envConfig
	envconfig.MustProcess(ctx, &env)

	receiver, err := githubevents.New(githubevents.Config{
		Secret:    env.WebhookSecret,
		EventsURL: env.EventsURL,
		Allow:     env.AllowedRepos,
	})
	if err != nil {
		log.Fatalf("invalid settings: %v", err)
	}

	srv := &http.Server{
		Addr:              env.ListenAddr,
		Handler:           receiver,
		ReadHeaderTimeout: 5 * time.Second,
		// GitHub gives up after 10 seconds.
		ReadTimeout: 10 * time.Second,
		IdleTimeout: time.Minute,
	}

	sendCtx, stopSending := context.WithCancel(context.Background())
	defer stopSending()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		receiver.Run(sendCtx)
	}()

	errCh := make(chan error, 1)
	go func() {
		log.Info("starting github-events", "addr", env.ListenAddr, "allowed_repos", env.AllowedRepos)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down github-events")
	case err := <-errCh:
		log.Fatalf("server error: %v", err)
	}

	// Together with the time that Run takes, this stays under the 10 seconds that Podman waits before it kills.
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	stopSending()
	<-sent
}

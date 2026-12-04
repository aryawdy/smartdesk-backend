// Command api runs the SmartDesk REST API and its background worker.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aryawdy/smartdesk-backend/internal/app"
	"github.com/aryawdy/smartdesk-backend/internal/attachment"
	"github.com/aryawdy/smartdesk-backend/internal/classifier"
	"github.com/aryawdy/smartdesk-backend/internal/config"
	"github.com/aryawdy/smartdesk-backend/internal/identity"
	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/migrations"
)

func main() {
	// "api healthcheck" lets container health probes work without curl/wget.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		return err
	}

	if cfg.SeedDemoData {
		pw := os.Getenv("SEED_DEMO_PASSWORD")
		if len(pw) < 8 {
			return errors.New("SEED_DEMO_PASSWORD (min 8 chars) is required when SEED_DEMO_DATA=true")
		}
		if err := identity.SeedDemo(ctx, pool, pw); err != nil {
			return err
		}
		slog.Warn("demo accounts seeded; do not enable SEED_DEMO_DATA in production")
	}

	model, err := classifier.NewDefault(cfg.ModelPath)
	if err != nil {
		return err
	}
	slog.Info("classifier ready", "model_version", model.Version)

	store, err := attachment.NewLocalStorage(cfg.StorageDir)
	if err != nil {
		return err
	}
	application, err := app.New(cfg, pool, model, store, notification.LogPusher{})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           application.Handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		application.Worker.Run(ctx)
	}()

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.HTTPAddr)
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		stop()
		<-workerDone
		return fmt.Errorf("server: %w", err)
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	<-workerDone
	return nil
}

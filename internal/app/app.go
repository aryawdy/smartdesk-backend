// Package app wires the feature packages into one HTTP handler and worker.
// Both cmd/api and the integration tests build the service through here.
package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/attachment"
	"github.com/aryawdy/smartdesk-backend/internal/classifier"
	"github.com/aryawdy/smartdesk-backend/internal/config"
	"github.com/aryawdy/smartdesk-backend/internal/dashboard"
	"github.com/aryawdy/smartdesk-backend/internal/identity"
	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
	"github.com/aryawdy/smartdesk-backend/internal/ticket"
	"github.com/aryawdy/smartdesk-backend/internal/worker"
)

type App struct {
	Handler http.Handler
	Worker  *worker.Worker
	Tickets *ticket.Service
}

func New(cfg config.Config, pool *pgxpool.Pool, clf classifier.Classifier, store attachment.Storage, pusher notification.Pusher) (*App, error) {
	tokens := auth.NewTokenIssuer(cfg.JWTSecret, cfg.AccessTTL)
	identitySvc, err := identity.NewService(pool, tokens, cfg.RefreshTTL)
	if err != nil {
		return nil, err
	}
	ticketSvc := ticket.NewService(pool, clf, cfg.ConfidenceThreshold)
	attachmentSvc := attachment.NewService(pool, store, cfg.MaxUploadBytes, cfg.JWTSecret, cfg.SignedURLTTL)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpx.Wrap(func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			return fmt.Errorf("database unreachable: %w", err)
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return nil
	}))
	identity.NewHandler(identitySvc, tokens).Register(mux)
	ticket.NewHandler(ticketSvc, tokens).Register(mux)
	attachment.NewHandler(attachmentSvc, tokens).Register(mux)
	notification.NewHandler(pool, tokens).Register(mux)
	dashboard.NewHandler(pool, tokens).Register(mux)

	return &App{
		Handler: httpx.Recover(httpx.Correlation(httpx.AccessLog(mux))),
		Worker:  worker.New(ticketSvc, pool, pusher, cfg.WorkerInterval),
		Tickets: ticketSvc,
	}, nil
}

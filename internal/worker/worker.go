// Package worker runs the periodic background jobs: waiting-ticket routing,
// SLA monitoring and push delivery of queued notifications.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
	"github.com/aryawdy/smartdesk-backend/internal/ticket"
)

const pushBatch = 100

type Worker struct {
	tickets  *ticket.Service
	pool     *pgxpool.Pool
	pusher   notification.Pusher
	interval time.Duration
}

func New(tickets *ticket.Service, pool *pgxpool.Pool, pusher notification.Pusher, interval time.Duration) *Worker {
	return &Worker{tickets: tickets, pool: pool, pusher: pusher, interval: interval}
}

// Run blocks until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		w.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce executes every job once. Failures are logged and never stop the loop.
func (w *Worker) RunOnce(ctx context.Context) {
	ctx = httpx.WithCorrelationID(ctx, "worker-"+httpx.NewCorrelationID())

	if n, err := w.tickets.AssignWaiting(ctx); err != nil {
		slog.ErrorContext(ctx, "assign waiting tickets failed", "error", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "assigned waiting tickets", "count", n)
	}
	if warned, breached, err := w.tickets.CheckSLA(ctx); err != nil {
		slog.ErrorContext(ctx, "sla check failed", "error", err)
	} else if warned+breached > 0 {
		slog.InfoContext(ctx, "sla check", "warned", warned, "breached", breached)
	}
	if _, err := notification.DispatchPending(ctx, w.pool, w.pusher, pushBatch); err != nil {
		slog.ErrorContext(ctx, "push dispatch failed", "error", err)
	}
}

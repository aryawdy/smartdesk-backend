// Package sla turns a ticket priority into response and resolution deadlines.
package sla

import (
	"context"
	"fmt"
	"time"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
)

// WarnFraction is the share of the resolution window after which a ticket is
// considered "near breach".
const WarnFraction = 0.8

type Policy struct {
	Priority          domain.Priority
	ResponseMinutes   int
	ResolutionMinutes int
}

type Deadlines struct {
	Response   time.Time
	Resolution time.Time
}

// Compute returns deadlines measured from the ticket creation time.
func (p Policy) Compute(createdAt time.Time) Deadlines {
	return Deadlines{
		Response:   createdAt.Add(time.Duration(p.ResponseMinutes) * time.Minute),
		Resolution: createdAt.Add(time.Duration(p.ResolutionMinutes) * time.Minute),
	}
}

// WarnAt returns the instant at which the near-breach warning is due.
func WarnAt(createdAt, resolutionDeadline time.Time) time.Time {
	window := resolutionDeadline.Sub(createdAt)
	return createdAt.Add(time.Duration(float64(window) * WarnFraction))
}

// PolicyFor loads the SLA policy of a priority.
func PolicyFor(ctx context.Context, q db.DBTX, p domain.Priority) (Policy, error) {
	pol := Policy{Priority: p}
	err := q.QueryRow(ctx,
		`SELECT response_minutes, resolution_minutes FROM sla_policies WHERE priority = $1`, string(p)).
		Scan(&pol.ResponseMinutes, &pol.ResolutionMinutes)
	if err != nil {
		return Policy{}, fmt.Errorf("load sla policy %q: %w", p, err)
	}
	return pol, nil
}

// Upsert stores the deadlines for a ticket, keeping responded/resolved times.
func Upsert(ctx context.Context, q db.DBTX, ticketID any, d Deadlines) error {
	_, err := q.Exec(ctx, `
		INSERT INTO sla_tracking (ticket_id, response_deadline, resolution_deadline)
		VALUES ($1, $2, $3)
		ON CONFLICT (ticket_id) DO UPDATE
		SET response_deadline = EXCLUDED.response_deadline,
		    resolution_deadline = EXCLUDED.resolution_deadline`,
		ticketID, d.Response, d.Resolution)
	if err != nil {
		return fmt.Errorf("upsert sla tracking: %w", err)
	}
	return nil
}

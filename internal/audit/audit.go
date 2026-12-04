// Package audit records who changed what on a ticket, with the correlation ID
// of the request (or background job) that caused it.
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
)

const (
	ActionTicketCreated    = "ticket_created"
	ActionPredicted        = "priority_predicted"
	ActionStatusChanged    = "status_changed"
	ActionPriorityOverride = "priority_overridden"
	ActionAssigned         = "assigned"
	ActionDeadlineChanged  = "deadline_changed"
	ActionSLAWarning       = "sla_warning"
	ActionSLABreached      = "sla_breached"
	ActionNote             = "technician_note"
	ActionPartsRecorded    = "parts_recorded"
	ActionCSAT             = "csat_submitted"
)

type Entry struct {
	TicketID uuid.UUID
	ActorID  *uuid.UUID // nil for system actions
	Action   string
	Old, New string
}

// Record appends an entry. Use the same transaction as the change it describes.
func Record(ctx context.Context, q db.DBTX, e Entry) error {
	_, err := q.Exec(ctx, `
		INSERT INTO audit_logs (ticket_id, actor_id, action, old_value, new_value, correlation_id)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		e.TicketID, e.ActorID, e.Action, e.Old, e.New, httpx.CorrelationID(ctx))
	if err != nil {
		return fmt.Errorf("record audit %s: %w", e.Action, err)
	}
	return nil
}

// Item is one row of a ticket timeline.
type Item struct {
	Action    string    `json:"action"`
	Old       string    `json:"old_value"`
	New       string    `json:"new_value"`
	ActorName string    `json:"actor_name"`
	CreatedAt time.Time `json:"created_at"`
}

// Timeline returns a ticket's audit entries oldest first.
func Timeline(ctx context.Context, q db.DBTX, ticketID uuid.UUID) ([]Item, error) {
	rows, err := q.Query(ctx, `
		SELECT a.action, a.old_value, a.new_value, COALESCE(u.name, 'Sistem'), a.created_at
		FROM audit_logs a LEFT JOIN users u ON u.id = a.actor_id
		WHERE a.ticket_id = $1 ORDER BY a.id`, ticketID)
	if err != nil {
		return nil, fmt.Errorf("query timeline: %w", err)
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.Action, &it.Old, &it.New, &it.ActorName, &it.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan timeline: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

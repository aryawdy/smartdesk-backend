// Package notification stores in-app notifications (the inbox) and delivers
// push messages through a Pusher. Inbox rows are written in the same
// transaction as the event that caused them (outbox pattern); the worker
// pushes them afterwards, so a failed push never loses the event.
package notification

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
)

const (
	TypeTicketCreated = "ticket_created"
	TypeAssigned      = "ticket_assigned"
	TypeStatusChanged = "status_changed"
	TypeComment       = "new_comment"
	TypeNeedsReview   = "needs_review"
	TypeUrgent        = "urgent_ticket"
	TypeOverride      = "priority_overridden"
	TypeSLAWarning    = "sla_warning"
	TypeSLABreached   = "sla_breached"
	TypeEscalated     = "escalated"
)

type Message struct {
	UserID   uuid.UUID
	Type     string
	TicketID uuid.UUID
	Title    string
	Body     string
}

// Enqueue writes inbox rows. Pass the caller's transaction.
func Enqueue(ctx context.Context, q db.DBTX, msgs ...Message) error {
	for _, m := range msgs {
		_, err := q.Exec(ctx, `
			INSERT INTO notifications (user_id, type, ticket_id, title, body)
			VALUES ($1, $2, $3, $4, $5)`,
			m.UserID, m.Type, m.TicketID, m.Title, m.Body)
		if err != nil {
			return fmt.Errorf("enqueue notification: %w", err)
		}
	}
	return nil
}

// SupervisorIDs returns the active supervisors, the audience for escalations.
func SupervisorIDs(ctx context.Context, q db.DBTX) ([]uuid.UUID, error) {
	rows, err := q.Query(ctx, `SELECT id FROM users WHERE role = 'supervisor' AND status = 'active'`)
	if err != nil {
		return nil, fmt.Errorf("query supervisors: %w", err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Item is the API representation of an inbox entry.
type Item struct {
	ID        uuid.UUID  `json:"id"`
	Type      string     `json:"type"`
	TicketID  *uuid.UUID `json:"ticket_id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Read      bool       `json:"read"`
	CreatedAt time.Time  `json:"created_at"`
}

func List(ctx context.Context, q db.DBTX, userID uuid.UUID, unreadOnly bool, limit, offset int) ([]Item, error) {
	rows, err := q.Query(ctx, `
		SELECT id, type, ticket_id, title, body, read_at IS NOT NULL, created_at
		FROM notifications
		WHERE user_id = $1 AND (NOT $2 OR read_at IS NULL)
		ORDER BY created_at DESC, id LIMIT $3 OFFSET $4`, userID, unreadOnly, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Type, &it.TicketID, &it.Title, &it.Body, &it.Read, &it.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func MarkRead(ctx context.Context, q db.DBTX, userID, id uuid.UUID) error {
	tag, err := q.Exec(ctx, `
		UPDATE notifications SET read_at = COALESCE(read_at, now())
		WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("mark notification read: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.NotFound("notification")
	}
	return nil
}

// Pusher delivers a push message to device tokens. Real implementations
// (FCM/APNs) must send only minimal data: type and ticket id, never content.
type Pusher interface {
	Send(ctx context.Context, tokens []string, msgType string, ticketID string) error
}

// LogPusher is the default Pusher: it only logs how many devices would be
// notified. Replace it with an FCM/APNs client in production.
type LogPusher struct{}

func (LogPusher) Send(ctx context.Context, tokens []string, msgType, ticketID string) error {
	slog.InfoContext(ctx, "push (log only)", "devices", len(tokens), "type", msgType, "ticket_id", ticketID)
	return nil
}

// DispatchPending pushes up to batch unpushed notifications and marks them.
// Notifications whose push fails stay pending and are retried next run.
func DispatchPending(ctx context.Context, pool interface {
	db.DBTX
}, p Pusher, batch int) (int, error) {
	rows, err := pool.Query(ctx, `
		SELECT n.id, n.user_id, n.type, COALESCE(n.ticket_id::text, '')
		FROM notifications n WHERE n.pushed_at IS NULL
		ORDER BY n.created_at LIMIT $1`, batch)
	if err != nil {
		return 0, fmt.Errorf("select pending notifications: %w", err)
	}
	type pending struct {
		id, userID uuid.UUID
		typ, tid   string
	}
	var list []pending
	for rows.Next() {
		var x pending
		if err := rows.Scan(&x.id, &x.userID, &x.typ, &x.tid); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	sent := 0
	for _, x := range list {
		tokens, err := deviceTokens(ctx, pool, x.userID)
		if err != nil {
			return sent, err
		}
		if len(tokens) > 0 {
			if err := p.Send(ctx, tokens, x.typ, x.tid); err != nil {
				slog.WarnContext(ctx, "push failed, will retry", "error", err, "notification_id", x.id)
				continue
			}
		}
		if _, err := pool.Exec(ctx, `UPDATE notifications SET pushed_at = now() WHERE id = $1`, x.id); err != nil {
			return sent, fmt.Errorf("mark pushed: %w", err)
		}
		sent++
	}
	return sent, nil
}

func deviceTokens(ctx context.Context, q db.DBTX, userID uuid.UUID) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT token FROM device_tokens WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("query device tokens: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

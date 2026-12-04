package ticket

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aryawdy/smartdesk-backend/internal/audit"
	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/internal/routing"
	"github.com/aryawdy/smartdesk-backend/internal/sla"
)

const backgroundBatch = 100

// SLA escalation levels stored in sla_tracking.escalation_level.
const (
	levelNormal   = 0
	levelWarned   = 1
	levelBreached = 2
)

// CheckSLA warns about tickets nearing their resolution deadline and
// escalates the ones that passed it. Rows are locked with SKIP LOCKED so
// several instances can run the check without duplicating notifications.
func (s *Service) CheckSLA(ctx context.Context) (warned, breached int, err error) {
	now := s.now()
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT s.ticket_id, s.resolution_deadline
			FROM sla_tracking s JOIN tickets t ON t.id = s.ticket_id
			WHERE s.resolved_at IS NULL
			  AND t.status NOT IN ('resolved','closed')
			  AND s.escalation_level < $2
			  AND (s.resolution_deadline <= $1
			       OR (s.escalation_level = $3
			           AND t.created_at + (s.resolution_deadline - t.created_at) * $4 <= $1))
			ORDER BY s.resolution_deadline
			LIMIT $5
			FOR UPDATE OF s SKIP LOCKED`,
			now, levelBreached, levelNormal, sla.WarnFraction, backgroundBatch)
		if err != nil {
			return fmt.Errorf("select sla candidates: %w", err)
		}
		type due struct {
			id       uuid.UUID
			deadline time.Time
		}
		var list []due
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.deadline); err != nil {
				rows.Close()
				return err
			}
			list = append(list, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, d := range list {
			isBreach := !now.Before(d.deadline)
			if err := s.escalateSLA(ctx, tx, d.id, isBreach); err != nil {
				return err
			}
			if isBreach {
				breached++
			} else {
				warned++
			}
		}
		return nil
	})
	return warned, breached, err
}

func (s *Service) escalateSLA(ctx context.Context, tx pgx.Tx, id uuid.UUID, breach bool) error {
	t, err := getTicket(ctx, tx, id, s.now(), true)
	if err != nil {
		return err
	}
	level, action, typ, title := levelWarned, audit.ActionSLAWarning, notification.TypeSLAWarning, "SLA hampir terlampaui"
	body := fmt.Sprintf("%s mendekati batas waktu penyelesaian.", t.Code)
	if breach {
		level, action, typ, title = levelBreached, audit.ActionSLABreached, notification.TypeSLABreached, "SLA terlampaui"
		body = fmt.Sprintf("%s melewati batas waktu penyelesaian.", t.Code)
	}
	if _, err := tx.Exec(ctx, `UPDATE sla_tracking SET escalation_level = $2 WHERE ticket_id = $1`, id, level); err != nil {
		return fmt.Errorf("update escalation level: %w", err)
	}
	if err := audit.Record(ctx, tx, audit.Entry{TicketID: id, Action: action,
		New: t.SLA.ResolutionDeadline.UTC().Format(time.RFC3339)}); err != nil {
		return err
	}

	if breach && t.Status != domain.StatusEscalated {
		if _, err := tx.Exec(ctx, `UPDATE tickets SET status = 'escalated', version = version + 1, updated_at = $2
			WHERE id = $1`, id, s.now()); err != nil {
			return fmt.Errorf("auto escalate: %w", err)
		}
		if err := audit.Record(ctx, tx, audit.Entry{TicketID: id, Action: audit.ActionStatusChanged,
			Old: string(t.Status), New: string(domain.StatusEscalated)}); err != nil {
			return err
		}
	}

	audience, err := notification.SupervisorIDs(ctx, tx)
	if err != nil {
		return err
	}
	if t.Assignee != nil {
		audience = append(audience, t.Assignee.ID)
	}
	msgs := make([]notification.Message, 0, len(audience))
	for _, u := range audience {
		msgs = append(msgs, notification.Message{UserID: u, Type: typ, TicketID: id, Title: title, Body: body})
	}
	return notification.Enqueue(ctx, tx, msgs...)
}

// AssignWaiting routes open tickets that found no technician at creation
// time, for example because everyone was inactive. Returns how many were assigned.
func (s *Service) AssignWaiting(ctx context.Context) (int, error) {
	assigned := 0
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT t.id, t.category FROM tickets t
			WHERE t.status = 'open'
			  AND NOT EXISTS (SELECT 1 FROM assignments a WHERE a.ticket_id = t.id AND a.status = 'active')
			ORDER BY t.created_at
			LIMIT $1
			FOR UPDATE OF t SKIP LOCKED`, backgroundBatch)
		if err != nil {
			return fmt.Errorf("select waiting tickets: %w", err)
		}
		type waiting struct {
			id       uuid.UUID
			category domain.Category
		}
		var list []waiting
		for rows.Next() {
			var w waiting
			if err := rows.Scan(&w.id, &w.category); err != nil {
				rows.Close()
				return err
			}
			list = append(list, w)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(list) == 0 {
			return nil
		}

		for _, w := range list {
			// Reload candidates each time so the load of earlier picks is counted.
			candidates, err := routing.Candidates(ctx, tx)
			if err != nil {
				return err
			}
			tech, ok := routing.Pick(candidates, w.category, uuid.Nil)
			if !ok {
				return nil // nobody available; try again next run
			}
			t, err := getTicket(ctx, tx, w.id, s.now(), false)
			if err != nil {
				return err
			}
			if err := s.assignTx(ctx, tx, t, tech.ID, tech.Name, nil); err != nil {
				return err
			}
			assigned++
		}
		return nil
	})
	return assigned, err
}

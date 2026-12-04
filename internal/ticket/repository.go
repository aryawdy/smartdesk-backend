package ticket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
)

const ticketColumns = `t.id, t.seq, t.subject, t.description, t.category, t.priority, t.status,
       t.probability::float8, t.needs_review, t.version, t.asset, t.location,
       t.created_at, t.updated_at,
       c.id, c.name,
       tu.id, tu.name, tu.level,
       s.response_deadline, s.resolution_deadline, s.responded_at, s.resolved_at, s.escalation_level`

const ticketFrom = `
FROM tickets t
JOIN users c ON c.id = t.customer_id
LEFT JOIN assignments a ON a.ticket_id = t.id AND a.status = 'active'
LEFT JOIN users tu ON tu.id = a.technician_id
LEFT JOIN sla_tracking s ON s.ticket_id = t.id`

const ticketSelect = "SELECT " + ticketColumns + ticketFrom

type scanner interface{ Scan(dest ...any) error }

func scanTicket(row scanner, now time.Time, withTotal bool) (Ticket, int, error) {
	var (
		t                     Ticket
		seq                   int64
		total                 int
		aID                   *uuid.UUID
		aName                 *string
		aLevel                *string
		respDL, resDL         *time.Time
		respondedAt, resolved *time.Time
		level                 *int
	)
	dest := []any{&t.ID, &seq, &t.Subject, &t.Description, &t.Category, &t.Priority, &t.Status,
		&t.Probability, &t.NeedsReview, &t.Version, &t.Asset, &t.Location,
		&t.CreatedAt, &t.UpdatedAt,
		&t.Customer.ID, &t.Customer.Name,
		&aID, &aName, &aLevel,
		&respDL, &resDL, &respondedAt, &resolved, &level}
	if withTotal {
		dest = append(dest, &total)
	}
	if err := row.Scan(dest...); err != nil {
		return Ticket{}, 0, err
	}
	t.Code = fmt.Sprintf("TKT-%03d", seq)
	if aID != nil {
		t.Assignee = &Assignee{ID: *aID, Name: *aName, Level: aLevel}
	}
	if respDL != nil && resDL != nil {
		sla := &SLA{ResponseDeadline: *respDL, ResolutionDeadline: *resDL,
			RespondedAt: respondedAt, ResolvedAt: resolved}
		if level != nil {
			sla.EscalationLevel = *level
		}
		if t.Status.IsActive() {
			rem := int64(resDL.Sub(now).Seconds())
			sla.RemainingSeconds = &rem
		}
		t.SLA = sla
	}
	return t, total, nil
}

func getTicket(ctx context.Context, q db.DBTX, id uuid.UUID, now time.Time, lock bool) (Ticket, error) {
	sql := ticketSelect + ` WHERE t.id = $1`
	if lock {
		sql += ` FOR UPDATE OF t`
	}
	t, _, err := scanTicket(q.QueryRow(ctx, sql, id), now, false)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, apperr.NotFound("ticket")
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("load ticket: %w", err)
	}
	return t, nil
}

// LoadAccess returns who may access a ticket. Used by other packages
// (attachments) to authorize without loading the whole ticket.
func LoadAccess(ctx context.Context, q db.DBTX, id uuid.UUID) (Access, error) {
	a := Access{TicketID: id}
	err := q.QueryRow(ctx, `
		SELECT t.customer_id, t.status, (SELECT technician_id FROM assignments
		                                  WHERE ticket_id = t.id AND status = 'active')
		FROM tickets t WHERE t.id = $1`, id).Scan(&a.CustomerID, &a.Status, &a.AssigneeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Access{}, apperr.NotFound("ticket")
	}
	if err != nil {
		return Access{}, fmt.Errorf("load ticket access: %w", err)
	}
	return a, nil
}

// ListFilter narrows a ticket list. Role scoping is applied separately.
type ListFilter struct {
	Statuses    []domain.Status
	Priority    domain.Priority
	NeedsReview *bool
	Unassigned  bool
	Limit       int
	Offset      int
}

func listTickets(ctx context.Context, q db.DBTX, userID uuid.UUID, role domain.Role, f ListFilter, now time.Time) (Page, error) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", fmt.Sprintf("$%d", len(args))))
	}
	switch role {
	case domain.RoleCustomer:
		add("t.customer_id = ?", userID)
	case domain.RoleTechnician:
		add("a.technician_id = ?", userID)
	}
	if len(f.Statuses) > 0 {
		ss := make([]string, len(f.Statuses))
		for i, s := range f.Statuses {
			ss[i] = string(s)
		}
		add("t.status = ANY(?)", ss)
	}
	if f.Priority != "" {
		add("t.priority = ?", string(f.Priority))
	}
	if f.NeedsReview != nil {
		add("t.needs_review = ?", *f.NeedsReview)
	}
	if f.Unassigned {
		where = append(where, "a.id IS NULL")
	}

	// count(*) OVER() is the last column (see scanTicket withTotal).
	sql := "SELECT " + ticketColumns + ", count(*) OVER()" + ticketFrom
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, f.Limit, f.Offset)
	sql += fmt.Sprintf(" ORDER BY t.created_at DESC, t.id LIMIT $%d OFFSET $%d", len(args)-1, len(args))

	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return Page{}, fmt.Errorf("list tickets: %w", err)
	}
	defer rows.Close()
	page := Page{Items: []Ticket{}, Limit: f.Limit, Offset: f.Offset}
	for rows.Next() {
		t, total, err := scanTicket(rows, now, true)
		if err != nil {
			return Page{}, fmt.Errorf("scan ticket: %w", err)
		}
		page.Items = append(page.Items, t)
		page.Total = total
	}
	return page, rows.Err()
}

func loadPrediction(ctx context.Context, q db.DBTX, ticketID uuid.UUID) (*Prediction, error) {
	var (
		p      Prediction
		scores []byte
	)
	err := q.QueryRow(ctx, `
		SELECT predicted_priority, confidence::float8, class_scores, model_version, needs_review
		FROM ml_predictions WHERE ticket_id = $1 AND active`, ticketID).
		Scan(&p.PredictedPriority, &p.Confidence, &scores, &p.ModelVersion, &p.NeedsReview)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load prediction: %w", err)
	}
	if err := json.Unmarshal(scores, &p.ClassScores); err != nil {
		return nil, fmt.Errorf("decode class scores: %w", err)
	}
	return &p, nil
}

func loadComments(ctx context.Context, q db.DBTX, ticketID uuid.UUID) ([]Comment, error) {
	rows, err := q.Query(ctx, `
		SELECT c.id, c.author_id, u.name, u.role, c.body, c.created_at
		FROM comments c JOIN users u ON u.id = c.author_id
		WHERE c.ticket_id = $1 ORDER BY c.created_at, c.id`, ticketID)
	if err != nil {
		return nil, fmt.Errorf("load comments: %w", err)
	}
	defer rows.Close()
	out := []Comment{}
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.AuthorID, &c.AuthorName, &c.AuthorRole, &c.Body, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func loadAttachments(ctx context.Context, q db.DBTX, ticketID uuid.UUID) ([]Attachment, error) {
	rows, err := q.Query(ctx, `
		SELECT id, kind, filename, mime, size_bytes, created_at
		FROM attachments WHERE ticket_id = $1 ORDER BY created_at, id`, ticketID)
	if err != nil {
		return nil, fmt.Errorf("load attachments: %w", err)
	}
	defer rows.Close()
	out := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.Kind, &a.Filename, &a.Mime, &a.SizeBytes, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

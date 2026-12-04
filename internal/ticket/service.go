// Package ticket implements the ticket lifecycle: creation with automatic
// priority classification, SLA and routing, status changes, escalation,
// supervisor overrides, comments and CSAT.
package ticket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/audit"
	"github.com/aryawdy/smartdesk-backend/internal/classifier"
	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/internal/routing"
	"github.com/aryawdy/smartdesk-backend/internal/sla"
)

const (
	maxSubjectLen     = 200
	maxDescriptionLen = 5000
	maxShortFieldLen  = 200
	maxCommentLen     = 2000
	maxNoteLen        = 2000
	maxReasonLen      = 500
	maxParts          = 20
	maxPartLen        = 100
	idempotencyKeyMax = 128
	DefaultPageSize   = 20
	MaxPageSize       = 100
)

type Service struct {
	pool      *pgxpool.Pool
	clf       classifier.Classifier
	threshold float64
	now       func() time.Time
}

func NewService(pool *pgxpool.Pool, clf classifier.Classifier, confidenceThreshold float64) *Service {
	return &Service{pool: pool, clf: clf, threshold: confidenceThreshold, now: time.Now}
}

// ---------------------------------------------------------------- create

type CreateInput struct {
	Subject     string          `json:"subject"`
	Description string          `json:"description"`
	Category    domain.Category `json:"category"`
	Asset       string          `json:"asset"`
	Location    string          `json:"location"`
}

func (in *CreateInput) normalize() error {
	in.Subject = strings.TrimSpace(in.Subject)
	in.Description = strings.TrimSpace(in.Description)
	in.Asset = strings.TrimSpace(in.Asset)
	in.Location = strings.TrimSpace(in.Location)
	switch {
	case in.Subject == "" || utf8.RuneCountInString(in.Subject) > maxSubjectLen:
		return apperr.BadRequest("invalid_subject", fmt.Sprintf("subject is required (max %d characters)", maxSubjectLen))
	case in.Description == "" || utf8.RuneCountInString(in.Description) > maxDescriptionLen:
		return apperr.BadRequest("invalid_description", fmt.Sprintf("description is required (max %d characters)", maxDescriptionLen))
	case !in.Category.Valid():
		return apperr.BadRequest("invalid_category", "category must be one of network_server, software, hardware, account, other")
	case utf8.RuneCountInString(in.Asset) > maxShortFieldLen || utf8.RuneCountInString(in.Location) > maxShortFieldLen:
		return apperr.BadRequest("invalid_field", fmt.Sprintf("asset and location must be at most %d characters", maxShortFieldLen))
	}
	return nil
}

func (in CreateInput) hash() string {
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Create stores a ticket, classifies its priority, applies the SLA policy,
// routes it to a technician and notifies the people involved, all in one
// transaction. A repeated call with the same idempotency key replays the
// original response instead of creating a duplicate.
func (s *Service) Create(ctx context.Context, actor auth.Principal, idemKey string, in CreateInput) (Detail, bool, error) {
	if actor.Role != domain.RoleCustomer {
		return Detail{}, false, apperr.Forbidden("only customers can create tickets")
	}
	idemKey = strings.TrimSpace(idemKey)
	if idemKey == "" || len(idemKey) > idempotencyKeyMax {
		return Detail{}, false, apperr.BadRequest("invalid_idempotency_key",
			fmt.Sprintf("Idempotency-Key header is required (max %d characters)", idempotencyKeyMax))
	}
	if err := in.normalize(); err != nil {
		return Detail{}, false, err
	}

	var (
		result   Detail
		replayed bool
	)
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO idempotency_keys (user_id, key, request_hash) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, actor.UserID, idemKey, in.hash())
		if err != nil {
			return fmt.Errorf("reserve idempotency key: %w", err)
		}
		if tag.RowsAffected() == 0 {
			replayed = true
			result, err = s.replay(ctx, tx, actor.UserID, idemKey, in.hash())
			return err
		}

		result, err = s.createTx(ctx, tx, actor, in)
		if err != nil {
			return err
		}
		body, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
		_, err = tx.Exec(ctx, `
			UPDATE idempotency_keys SET response_status = 201, response_body = $3
			WHERE user_id = $1 AND key = $2`, actor.UserID, idemKey, body)
		if err != nil {
			return fmt.Errorf("store idempotent response: %w", err)
		}
		return nil
	})
	if err != nil {
		return Detail{}, false, err
	}
	return result, replayed, nil
}

func (s *Service) replay(ctx context.Context, q db.DBTX, userID uuid.UUID, key, hash string) (Detail, error) {
	var (
		storedHash string
		body       []byte
	)
	err := q.QueryRow(ctx, `
		SELECT request_hash, response_body FROM idempotency_keys WHERE user_id = $1 AND key = $2`,
		userID, key).Scan(&storedHash, &body)
	if err != nil {
		return Detail{}, fmt.Errorf("load idempotent response: %w", err)
	}
	if storedHash != hash {
		return Detail{}, apperr.Unprocessable("idempotency_key_reused",
			"this Idempotency-Key was already used with a different request")
	}
	if body == nil {
		return Detail{}, apperr.Conflict("request_in_progress", "the original request is still being processed")
	}
	var d Detail
	if err := json.Unmarshal(body, &d); err != nil {
		return Detail{}, fmt.Errorf("decode stored response: %w", err)
	}
	return d, nil
}

func (s *Service) createTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, in CreateInput) (Detail, error) {
	pred := s.clf.Predict(in.Subject + ". " + in.Description)
	needsReview := pred.Confidence < s.threshold

	candidates, err := routing.Candidates(ctx, tx)
	if err != nil {
		return Detail{}, err
	}
	tech, assigned := routing.Pick(candidates, in.Category, uuid.Nil)
	status := domain.StatusOpen
	if assigned {
		status = domain.StatusAssigned
	}

	var (
		id        uuid.UUID
		seq       int64
		createdAt time.Time
	)
	err = tx.QueryRow(ctx, `
		INSERT INTO tickets (customer_id, subject, description, category, priority, status,
		                     probability, needs_review, asset, location)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, seq, created_at`,
		actor.UserID, in.Subject, in.Description, in.Category, pred.Priority, status,
		pred.Confidence, needsReview, in.Asset, in.Location).Scan(&id, &seq, &createdAt)
	if err != nil {
		return Detail{}, fmt.Errorf("insert ticket: %w", err)
	}
	code := fmt.Sprintf("TKT-%03d", seq)

	scores, err := json.Marshal(pred.Scores)
	if err != nil {
		return Detail{}, fmt.Errorf("encode scores: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO ml_predictions (ticket_id, predicted_priority, class_scores, confidence, model_version, needs_review)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		id, pred.Priority, scores, pred.Confidence, pred.ModelVersion, needsReview); err != nil {
		return Detail{}, fmt.Errorf("insert prediction: %w", err)
	}

	policy, err := sla.PolicyFor(ctx, tx, pred.Priority)
	if err != nil {
		return Detail{}, err
	}
	deadlines := policy.Compute(createdAt)
	if err := sla.Upsert(ctx, tx, id, deadlines); err != nil {
		return Detail{}, err
	}

	actorID := actor.UserID
	entries := []audit.Entry{
		{TicketID: id, ActorID: &actorID, Action: audit.ActionTicketCreated, New: string(domain.StatusOpen)},
		{TicketID: id, Action: audit.ActionPredicted, New: fmt.Sprintf("%s (%.0f%%, %s)", pred.Priority, pred.Confidence*100, pred.ModelVersion)},
		{TicketID: id, Action: audit.ActionDeadlineChanged, New: deadlines.Resolution.UTC().Format(time.RFC3339)},
	}
	msgs := []notification.Message{{
		UserID: actor.UserID, Type: notification.TypeTicketCreated, TicketID: id,
		Title: "Tiket berhasil dibuat",
		Body:  fmt.Sprintf("%s dibuat dengan prioritas %s.", code, pred.Priority),
	}}
	if assigned {
		if _, err := tx.Exec(ctx, `INSERT INTO assignments (ticket_id, technician_id) VALUES ($1, $2)`, id, tech.ID); err != nil {
			return Detail{}, fmt.Errorf("insert assignment: %w", err)
		}
		entries = append(entries, audit.Entry{TicketID: id, Action: audit.ActionAssigned, New: tech.Name},
			audit.Entry{TicketID: id, Action: audit.ActionStatusChanged, Old: string(domain.StatusOpen), New: string(status)})
		msgs = append(msgs, notification.Message{
			UserID: tech.ID, Type: notification.TypeAssigned, TicketID: id,
			Title: "Penugasan baru", Body: fmt.Sprintf("%s (%s) ditugaskan kepada Anda.", code, pred.Priority),
		})
	}
	supervisors, err := notification.SupervisorIDs(ctx, tx)
	if err != nil {
		return Detail{}, err
	}
	for _, sup := range supervisors {
		switch {
		case needsReview:
			msgs = append(msgs, notification.Message{UserID: sup, Type: notification.TypeNeedsReview, TicketID: id,
				Title: "Verifikasi prioritas", Body: fmt.Sprintf("%s memiliki confidence rendah dan perlu ditinjau.", code)})
		case pred.Priority == domain.PriorityUrgent:
			msgs = append(msgs, notification.Message{UserID: sup, Type: notification.TypeUrgent, TicketID: id,
				Title: "Tiket urgent baru", Body: fmt.Sprintf("%s: %s", code, in.Subject)})
		}
	}
	for _, e := range entries {
		if err := audit.Record(ctx, tx, e); err != nil {
			return Detail{}, err
		}
	}
	if err := notification.Enqueue(ctx, tx, msgs...); err != nil {
		return Detail{}, err
	}
	return s.loadDetail(ctx, tx, id)
}

// ---------------------------------------------------------------- read

func (s *Service) loadDetail(ctx context.Context, q db.DBTX, id uuid.UUID) (Detail, error) {
	t, err := getTicket(ctx, q, id, s.now(), false)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Ticket: t}
	if d.Prediction, err = loadPrediction(ctx, q, id); err != nil {
		return Detail{}, err
	}
	if d.Comments, err = loadComments(ctx, q, id); err != nil {
		return Detail{}, err
	}
	if d.Attachments, err = loadAttachments(ctx, q, id); err != nil {
		return Detail{}, err
	}
	if d.Timeline, err = audit.Timeline(ctx, q, id); err != nil {
		return Detail{}, err
	}
	return d, nil
}

// Get returns a ticket the caller may see. Tickets of other people are
// reported as not found so their existence is not revealed.
func (s *Service) Get(ctx context.Context, actor auth.Principal, id uuid.UUID) (Detail, error) {
	access, err := LoadAccess(ctx, s.pool, id)
	if err != nil {
		return Detail{}, err
	}
	if !access.CanView(actor.UserID, actor.Role) {
		return Detail{}, apperr.NotFound("ticket")
	}
	return s.loadDetail(ctx, s.pool, id)
}

func (s *Service) List(ctx context.Context, actor auth.Principal, f ListFilter) (Page, error) {
	if f.Limit <= 0 {
		f.Limit = DefaultPageSize
	}
	if f.Limit > MaxPageSize {
		f.Limit = MaxPageSize
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.NeedsReview != nil || f.Unassigned {
		if actor.Role != domain.RoleSupervisor {
			return Page{}, apperr.Forbidden("only supervisors can filter by review or assignment")
		}
	}
	return listTickets(ctx, s.pool, actor.UserID, actor.Role, f, s.now())
}

// ---------------------------------------------------------------- status

type StatusInput struct {
	Status          domain.Status `json:"status"`
	ExpectedVersion int           `json:"expected_version"`
	Note            string        `json:"note"`
	Parts           []string      `json:"parts"`
}

func (in *StatusInput) normalize() error {
	in.Note = strings.TrimSpace(in.Note)
	if !in.Status.Valid() {
		return apperr.BadRequest("invalid_status", "unknown status")
	}
	if in.ExpectedVersion < 1 {
		return apperr.BadRequest("invalid_version", "expected_version is required")
	}
	if utf8.RuneCountInString(in.Note) > maxNoteLen {
		return apperr.BadRequest("invalid_note", fmt.Sprintf("note must be at most %d characters", maxNoteLen))
	}
	if len(in.Parts) > maxParts {
		return apperr.BadRequest("invalid_parts", fmt.Sprintf("at most %d parts", maxParts))
	}
	for i, p := range in.Parts {
		in.Parts[i] = strings.TrimSpace(p)
		if in.Parts[i] == "" || utf8.RuneCountInString(in.Parts[i]) > maxPartLen {
			return apperr.BadRequest("invalid_parts", fmt.Sprintf("each part must be 1-%d characters", maxPartLen))
		}
	}
	return nil
}

// ChangeStatus applies a validated, version-checked status transition.
func (s *Service) ChangeStatus(ctx context.Context, actor auth.Principal, id uuid.UUID, in StatusInput) (Detail, error) {
	if err := in.normalize(); err != nil {
		return Detail{}, err
	}
	var out Detail
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.lockForActor(ctx, tx, actor, id, in.ExpectedVersion)
		if err != nil {
			return err
		}
		if err := CheckTransition(t.Status, in.Status, actor.Role); err != nil {
			return err
		}
		// Technicians must explain a hand-off; the mobile form marks the note "Wajib".
		if actor.Role == domain.RoleTechnician && in.Note == "" &&
			(in.Status == domain.StatusResolved || in.Status == domain.StatusEscalated) {
			return apperr.BadRequest("note_required", "a technician note is required to resolve or escalate")
		}
		if err := s.applyStatus(ctx, tx, actor, t, in); err != nil {
			return err
		}
		out, err = s.loadDetail(ctx, tx, id)
		return err
	})
	return out, err
}

func (s *Service) applyStatus(ctx context.Context, tx pgx.Tx, actor auth.Principal, t Ticket, in StatusInput) error {
	now := s.now()
	var closedAt *time.Time
	if in.Status == domain.StatusClosed {
		closedAt = &now
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tickets SET status = $2, version = version + 1, updated_at = $3, closed_at = $4
		WHERE id = $1`, t.ID, in.Status, now, closedAt); err != nil {
		return fmt.Errorf("update status: %w", err)
	}

	switch in.Status {
	case domain.StatusInProgress:
		if _, err := tx.Exec(ctx, `UPDATE assignments SET accepted_at = COALESCE(accepted_at, $2)
			WHERE ticket_id = $1 AND status = 'active'`, t.ID, now); err != nil {
			return fmt.Errorf("mark accepted: %w", err)
		}
		// First technician action counts as the SLA response; a reopen clears resolution.
		if _, err := tx.Exec(ctx, `UPDATE sla_tracking
			SET responded_at = COALESCE(responded_at, $2), resolved_at = NULL WHERE ticket_id = $1`, t.ID, now); err != nil {
			return fmt.Errorf("update sla response: %w", err)
		}
	case domain.StatusResolved:
		if _, err := tx.Exec(ctx, `UPDATE sla_tracking SET resolved_at = $2,
			responded_at = COALESCE(responded_at, $2) WHERE ticket_id = $1`, t.ID, now); err != nil {
			return fmt.Errorf("update sla resolution: %w", err)
		}
	case domain.StatusClosed:
		if _, err := tx.Exec(ctx, `UPDATE assignments SET status = 'completed'
			WHERE ticket_id = $1 AND status = 'active'`, t.ID); err != nil {
			return fmt.Errorf("complete assignment: %w", err)
		}
	}

	actorID := actor.UserID
	entries := []audit.Entry{{TicketID: t.ID, ActorID: &actorID, Action: audit.ActionStatusChanged,
		Old: string(t.Status), New: string(in.Status)}}
	if in.Note != "" {
		entries = append(entries, audit.Entry{TicketID: t.ID, ActorID: &actorID, Action: audit.ActionNote, New: in.Note})
	}
	if len(in.Parts) > 0 {
		entries = append(entries, audit.Entry{TicketID: t.ID, ActorID: &actorID, Action: audit.ActionPartsRecorded,
			New: strings.Join(in.Parts, ", ")})
	}
	for _, e := range entries {
		if err := audit.Record(ctx, tx, e); err != nil {
			return err
		}
	}

	msgs := []notification.Message{}
	statusMsg := func(user uuid.UUID, typ string) notification.Message {
		return notification.Message{UserID: user, Type: typ, TicketID: t.ID,
			Title: "Status tiket diperbarui", Body: fmt.Sprintf("%s kini berstatus %s.", t.Code, in.Status)}
	}
	if actor.UserID != t.Customer.ID {
		msgs = append(msgs, statusMsg(t.Customer.ID, notification.TypeStatusChanged))
	}
	if t.Assignee != nil && t.Assignee.ID != actor.UserID {
		msgs = append(msgs, statusMsg(t.Assignee.ID, notification.TypeStatusChanged))
	}
	if in.Status == domain.StatusEscalated {
		supervisors, err := notification.SupervisorIDs(ctx, tx)
		if err != nil {
			return err
		}
		for _, sup := range supervisors {
			if sup == actor.UserID {
				continue
			}
			msgs = append(msgs, notification.Message{UserID: sup, Type: notification.TypeEscalated, TicketID: t.ID,
				Title: "Eskalasi tiket", Body: fmt.Sprintf("%s dieskalasi dan membutuhkan keputusan Anda.", t.Code)})
		}
	}
	return notification.Enqueue(ctx, tx, msgs...)
}

// lockForActor locks the ticket row, verifies the actor may act on it and
// that the client saw the latest version (optimistic locking).
func (s *Service) lockForActor(ctx context.Context, tx pgx.Tx, actor auth.Principal, id uuid.UUID, expectedVersion int) (Ticket, error) {
	t, err := getTicket(ctx, tx, id, s.now(), true)
	if err != nil {
		return Ticket{}, err
	}
	access := Access{CustomerID: t.Customer.ID}
	if t.Assignee != nil {
		access.AssigneeID = &t.Assignee.ID
	}
	if !access.CanView(actor.UserID, actor.Role) {
		return Ticket{}, apperr.NotFound("ticket")
	}
	if expectedVersion != 0 && t.Version != expectedVersion {
		return Ticket{}, apperr.Conflict("version_conflict",
			fmt.Sprintf("ticket was changed by someone else (current version %d); refresh and retry", t.Version))
	}
	return t, nil
}

// ---------------------------------------------------------------- assignment

type AssignInput struct {
	TechnicianID    uuid.UUID `json:"technician_id"`
	ExpectedVersion int       `json:"expected_version"`
}

// Assign (re)assigns the ticket to a technician. Supervisor only.
func (s *Service) Assign(ctx context.Context, actor auth.Principal, id uuid.UUID, in AssignInput) (Detail, error) {
	if actor.Role != domain.RoleSupervisor {
		return Detail{}, apperr.Forbidden("only supervisors can assign tickets")
	}
	if in.ExpectedVersion < 1 {
		return Detail{}, apperr.BadRequest("invalid_version", "expected_version is required")
	}
	var out Detail
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.lockForActor(ctx, tx, actor, id, in.ExpectedVersion)
		if err != nil {
			return err
		}
		if !t.Status.IsActive() {
			return apperr.Unprocessable("ticket_not_active", "resolved or closed tickets cannot be reassigned")
		}
		var techName string
		err = tx.QueryRow(ctx, `SELECT name FROM users WHERE id = $1 AND role = 'technician' AND status = 'active'`,
			in.TechnicianID).Scan(&techName)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.BadRequest("invalid_technician", "technician not found or inactive")
		}
		if err != nil {
			return fmt.Errorf("load technician: %w", err)
		}
		actorID := actor.UserID
		if err := s.assignTx(ctx, tx, t, in.TechnicianID, techName, &actorID); err != nil {
			return err
		}
		out, err = s.loadDetail(ctx, tx, id)
		return err
	})
	return out, err
}

// assignTx moves an existing ticket to a technician and marks it assigned.
// actorID is nil for system routing.
func (s *Service) assignTx(ctx context.Context, tx pgx.Tx, t Ticket, techID uuid.UUID, techName string, actorID *uuid.UUID) error {
	if t.Assignee != nil && t.Assignee.ID == techID {
		return apperr.Unprocessable("no_change", "ticket is already assigned to this technician")
	}
	if _, err := tx.Exec(ctx, `UPDATE assignments SET status = 'reassigned'
		WHERE ticket_id = $1 AND status = 'active'`, t.ID); err != nil {
		return fmt.Errorf("close assignment: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assignments (ticket_id, technician_id) VALUES ($1, $2)`, t.ID, techID); err != nil {
		return fmt.Errorf("insert assignment: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE tickets SET status = 'assigned', version = version + 1, updated_at = $2
		WHERE id = $1`, t.ID, s.now()); err != nil {
		return fmt.Errorf("update ticket: %w", err)
	}
	oldName := ""
	if t.Assignee != nil {
		oldName = t.Assignee.Name
	}
	for _, e := range []audit.Entry{
		{TicketID: t.ID, ActorID: actorID, Action: audit.ActionAssigned, Old: oldName, New: techName},
		{TicketID: t.ID, ActorID: actorID, Action: audit.ActionStatusChanged, Old: string(t.Status), New: string(domain.StatusAssigned)},
	} {
		if err := audit.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	msgs := []notification.Message{
		{UserID: techID, Type: notification.TypeAssigned, TicketID: t.ID,
			Title: "Penugasan baru", Body: fmt.Sprintf("%s (%s) ditugaskan kepada Anda.", t.Code, t.Priority)},
		{UserID: t.Customer.ID, Type: notification.TypeAssigned, TicketID: t.ID,
			Title: "Teknisi ditugaskan", Body: fmt.Sprintf("%s ditangani oleh %s.", t.Code, techName)},
	}
	if t.Assignee != nil {
		msgs = append(msgs, notification.Message{UserID: t.Assignee.ID, Type: notification.TypeAssigned, TicketID: t.ID,
			Title: "Tiket dialihkan", Body: fmt.Sprintf("%s dialihkan ke teknisi lain.", t.Code)})
	}
	return notification.Enqueue(ctx, tx, msgs...)
}

// ---------------------------------------------------------------- override

type OverrideInput struct {
	Priority        domain.Priority `json:"priority"`
	Reason          string          `json:"reason"`
	ExpectedVersion int             `json:"expected_version"`
}

// OverridePriority lets a supervisor correct the predicted priority. The
// reason is mandatory, the correction is stored for retraining and the SLA
// deadlines are recomputed from the ticket's creation time.
func (s *Service) OverridePriority(ctx context.Context, actor auth.Principal, id uuid.UUID, in OverrideInput) (Detail, error) {
	if actor.Role != domain.RoleSupervisor {
		return Detail{}, apperr.Forbidden("only supervisors can override priority")
	}
	in.Reason = strings.TrimSpace(in.Reason)
	switch {
	case !in.Priority.Valid():
		return Detail{}, apperr.BadRequest("invalid_priority", "priority must be low, medium, high or urgent")
	case in.Reason == "" || utf8.RuneCountInString(in.Reason) > maxReasonLen:
		return Detail{}, apperr.BadRequest("invalid_reason", fmt.Sprintf("reason is required (max %d characters)", maxReasonLen))
	case in.ExpectedVersion < 1:
		return Detail{}, apperr.BadRequest("invalid_version", "expected_version is required")
	}

	var out Detail
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.lockForActor(ctx, tx, actor, id, in.ExpectedVersion)
		if err != nil {
			return err
		}
		if !t.Status.IsActive() {
			return apperr.Unprocessable("ticket_not_active", "priority of resolved or closed tickets cannot be changed")
		}
		if t.Priority == in.Priority && !t.NeedsReview {
			return apperr.Unprocessable("no_change", "ticket already has this priority")
		}
		if _, err := tx.Exec(ctx, `UPDATE tickets SET priority = $2, needs_review = false,
			version = version + 1, updated_at = $3 WHERE id = $1`, id, in.Priority, s.now()); err != nil {
			return fmt.Errorf("update priority: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO priority_overrides (ticket_id, supervisor_id, old_priority, new_priority, reason)
			VALUES ($1, $2, $3, $4, $5)`, id, actor.UserID, t.Priority, in.Priority, in.Reason); err != nil {
			return fmt.Errorf("store override: %w", err)
		}
		policy, err := sla.PolicyFor(ctx, tx, in.Priority)
		if err != nil {
			return err
		}
		deadlines := policy.Compute(t.CreatedAt)
		if err := sla.Upsert(ctx, tx, id, deadlines); err != nil {
			return err
		}
		// Deadlines moved, so previous warning/breach levels no longer apply.
		if _, err := tx.Exec(ctx, `UPDATE sla_tracking SET escalation_level = 0 WHERE ticket_id = $1`, id); err != nil {
			return fmt.Errorf("reset escalation level: %w", err)
		}

		actorID := actor.UserID
		for _, e := range []audit.Entry{
			{TicketID: id, ActorID: &actorID, Action: audit.ActionPriorityOverride,
				Old: string(t.Priority), New: fmt.Sprintf("%s (%s)", in.Priority, in.Reason)},
			{TicketID: id, ActorID: &actorID, Action: audit.ActionDeadlineChanged,
				New: deadlines.Resolution.UTC().Format(time.RFC3339)},
		} {
			if err := audit.Record(ctx, tx, e); err != nil {
				return err
			}
		}
		msgs := []notification.Message{{UserID: t.Customer.ID, Type: notification.TypeOverride, TicketID: id,
			Title: "Prioritas diperbarui", Body: fmt.Sprintf("%s kini berprioritas %s.", t.Code, in.Priority)}}
		if t.Assignee != nil {
			msgs = append(msgs, notification.Message{UserID: t.Assignee.ID, Type: notification.TypeOverride, TicketID: id,
				Title: "Prioritas diperbarui", Body: fmt.Sprintf("%s kini berprioritas %s.", t.Code, in.Priority)})
		}
		if err := notification.Enqueue(ctx, tx, msgs...); err != nil {
			return err
		}
		out, err = s.loadDetail(ctx, tx, id)
		return err
	})
	return out, err
}

// ---------------------------------------------------------------- comments

func (s *Service) AddComment(ctx context.Context, actor auth.Principal, id uuid.UUID, body string) (Comment, error) {
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > maxCommentLen {
		return Comment{}, apperr.BadRequest("invalid_comment", fmt.Sprintf("comment is required (max %d characters)", maxCommentLen))
	}
	var out Comment
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.lockForActor(ctx, tx, actor, id, 0)
		if err != nil {
			return err
		}
		if t.Status == domain.StatusClosed {
			return apperr.Unprocessable("ticket_closed", "closed tickets cannot receive comments")
		}
		var name string
		err = tx.QueryRow(ctx, `
			WITH c AS (INSERT INTO comments (ticket_id, author_id, body) VALUES ($1, $2, $3)
			           RETURNING id, created_at)
			SELECT c.id, c.created_at, u.name FROM c, users u WHERE u.id = $2`,
			id, actor.UserID, body).Scan(&out.ID, &out.CreatedAt, &name)
		if err != nil {
			return fmt.Errorf("insert comment: %w", err)
		}
		out.AuthorID, out.AuthorName, out.AuthorRole, out.Body = actor.UserID, name, actor.Role, body

		now := s.now()
		if actor.Role != domain.RoleCustomer {
			if _, err := tx.Exec(ctx, `UPDATE sla_tracking SET responded_at = COALESCE(responded_at, $2)
				WHERE ticket_id = $1`, id, now); err != nil {
				return fmt.Errorf("update sla response: %w", err)
			}
		}
		// A customer's reply puts a waiting ticket back to work.
		if actor.Role == domain.RoleCustomer && t.Status == domain.StatusWaitingCustomer {
			if _, err := tx.Exec(ctx, `UPDATE tickets SET status = 'in_progress', version = version + 1, updated_at = $2
				WHERE id = $1`, id, now); err != nil {
				return fmt.Errorf("resume ticket: %w", err)
			}
			if err := audit.Record(ctx, tx, audit.Entry{TicketID: id, ActorID: &actor.UserID, Action: audit.ActionStatusChanged,
				Old: string(domain.StatusWaitingCustomer), New: string(domain.StatusInProgress)}); err != nil {
				return err
			}
		}

		var msgs []notification.Message
		add := func(user uuid.UUID) {
			if user != actor.UserID {
				msgs = append(msgs, notification.Message{UserID: user, Type: notification.TypeComment, TicketID: id,
					Title: "Komentar baru", Body: fmt.Sprintf("Ada pesan baru pada %s.", t.Code)})
			}
		}
		add(t.Customer.ID)
		if t.Assignee != nil {
			add(t.Assignee.ID)
		}
		return notification.Enqueue(ctx, tx, msgs...)
	})
	return out, err
}

// ---------------------------------------------------------------- CSAT

type CSATInput struct {
	Rating  int    `json:"rating"`
	Comment string `json:"comment"`
}

// SubmitCSAT stores the customer's satisfaction survey: once per ticket and
// only after the ticket is closed.
func (s *Service) SubmitCSAT(ctx context.Context, actor auth.Principal, id uuid.UUID, in CSATInput) error {
	if actor.Role != domain.RoleCustomer {
		return apperr.Forbidden("only the ticket's customer can submit a survey")
	}
	in.Comment = strings.TrimSpace(in.Comment)
	if in.Rating < 1 || in.Rating > 5 {
		return apperr.BadRequest("invalid_rating", "rating must be between 1 and 5")
	}
	if utf8.RuneCountInString(in.Comment) > maxCommentLen {
		return apperr.BadRequest("invalid_comment", fmt.Sprintf("comment must be at most %d characters", maxCommentLen))
	}
	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := s.lockForActor(ctx, tx, actor, id, 0)
		if err != nil {
			return err
		}
		if t.Status != domain.StatusClosed {
			return apperr.Unprocessable("ticket_not_closed", "survey is only available after the ticket is closed")
		}
		_, err = tx.Exec(ctx, `INSERT INTO surveys_csat (ticket_id, rating, comment) VALUES ($1, $2, $3)`,
			id, in.Rating, in.Comment)
		if db.IsUniqueViolation(err) {
			return apperr.Conflict("csat_exists", "a survey was already submitted for this ticket")
		}
		if err != nil {
			return fmt.Errorf("insert csat: %w", err)
		}
		return audit.Record(ctx, tx, audit.Entry{TicketID: id, ActorID: &actor.UserID,
			Action: audit.ActionCSAT, New: fmt.Sprintf("%d/5", in.Rating)})
	})
}

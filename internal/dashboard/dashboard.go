// Package dashboard serves the aggregate numbers shown on the home screens.
package dashboard

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
)

type Handler struct {
	pool   *pgxpool.Pool
	tokens *auth.TokenIssuer
	now    func() time.Time
}

func NewHandler(pool *pgxpool.Pool, tokens *auth.TokenIssuer) *Handler {
	return &Handler{pool: pool, tokens: tokens, now: time.Now}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/dashboard", h.tokens.Authenticate(domain.RoleCustomer, domain.RoleTechnician)(h.personal))
	mux.HandleFunc("GET /v1/supervisor/summary", h.tokens.Authenticate(domain.RoleSupervisor)(h.supervisor))
	mux.HandleFunc("GET /v1/team/load", h.tokens.Authenticate(domain.RoleSupervisor)(h.teamLoad))
}

// PersonalStats are the counters of a customer's or technician's own tickets.
type PersonalStats struct {
	Active    int `json:"active"`
	Urgent    int `json:"urgent"`
	Escalated int `json:"escalated"`
	Resolved  int `json:"resolved"`
	Closed    int `json:"closed"`
}

func (h *Handler) personal(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	scope := "t.customer_id = $1"
	if p.Role == domain.RoleTechnician {
		scope = "t.id IN (SELECT ticket_id FROM assignments WHERE technician_id = $1 AND status IN ('active','completed'))"
	}
	var s PersonalStats
	err := h.pool.QueryRow(r.Context(), fmt.Sprintf(`
		SELECT count(*) FILTER (WHERE t.status NOT IN ('resolved','closed')),
		       count(*) FILTER (WHERE t.status NOT IN ('resolved','closed') AND t.priority = 'urgent'),
		       count(*) FILTER (WHERE t.status = 'escalated'),
		       count(*) FILTER (WHERE t.status = 'resolved'),
		       count(*) FILTER (WHERE t.status = 'closed')
		FROM tickets t WHERE %s`, scope), p.UserID).
		Scan(&s.Active, &s.Urgent, &s.Escalated, &s.Resolved, &s.Closed)
	if err != nil {
		return fmt.Errorf("personal stats: %w", err)
	}
	httpx.JSON(w, http.StatusOK, s)
	return nil
}

type CategoryCount struct {
	Category domain.Category `json:"category"`
	Count    int             `json:"count"`
}

type SupervisorSummary struct {
	ActiveTickets     int             `json:"active_tickets"`
	UrgentActive      int             `json:"urgent_active"`
	SLABreached       int             `json:"sla_breached"`
	SLANearBreach     int             `json:"sla_near_breach"`
	NeedsReview       int             `json:"needs_review"`
	Escalated         int             `json:"escalated"`
	Unassigned        int             `json:"unassigned"`
	CreatedLast24h    int             `json:"created_last_24h"`
	AvgResponseMin    *float64        `json:"avg_response_minutes"`
	AvgCSAT           *float64        `json:"avg_csat"`
	CategoriesLast24h []CategoryCount `json:"categories_last_24h"`
}

func (h *Handler) supervisor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	since := h.now().Add(-24 * time.Hour)
	var s SupervisorSummary
	err := h.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE t.status NOT IN ('resolved','closed')),
		       count(*) FILTER (WHERE t.status NOT IN ('resolved','closed') AND t.priority = 'urgent'),
		       count(*) FILTER (WHERE t.status NOT IN ('resolved','closed') AND sl.escalation_level = 2),
		       count(*) FILTER (WHERE t.status NOT IN ('resolved','closed') AND sl.escalation_level = 1),
		       count(*) FILTER (WHERE t.needs_review AND t.status NOT IN ('resolved','closed')),
		       count(*) FILTER (WHERE t.status = 'escalated'),
		       count(*) FILTER (WHERE t.status = 'open'),
		       count(*) FILTER (WHERE t.created_at >= $1),
		       avg(extract(epoch FROM (sl.responded_at - t.created_at)) / 60)
		            FILTER (WHERE sl.responded_at IS NOT NULL)
		FROM tickets t LEFT JOIN sla_tracking sl ON sl.ticket_id = t.id`, since).
		Scan(&s.ActiveTickets, &s.UrgentActive, &s.SLABreached, &s.SLANearBreach, &s.NeedsReview,
			&s.Escalated, &s.Unassigned, &s.CreatedLast24h, &s.AvgResponseMin)
	if err != nil {
		return fmt.Errorf("supervisor summary: %w", err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT avg(rating)::float8 FROM surveys_csat`).Scan(&s.AvgCSAT); err != nil {
		return fmt.Errorf("csat average: %w", err)
	}

	rows, err := h.pool.Query(ctx, `
		SELECT category, count(*) FROM tickets WHERE created_at >= $1
		GROUP BY category ORDER BY count(*) DESC, category`, since)
	if err != nil {
		return fmt.Errorf("category counts: %w", err)
	}
	defer rows.Close()
	s.CategoriesLast24h = []CategoryCount{}
	for rows.Next() {
		var c CategoryCount
		if err := rows.Scan(&c.Category, &c.Count); err != nil {
			return err
		}
		s.CategoriesLast24h = append(s.CategoriesLast24h, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, s)
	return nil
}

type TechnicianLoad struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Level       *string   `json:"level"`
	ActiveCount int       `json:"active_tickets"`
	UrgentCount int       `json:"urgent_tickets"`
}

func (h *Handler) teamLoad(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.pool.Query(r.Context(), `
		SELECT u.id, u.name, u.level,
		       count(t.id) FILTER (WHERE t.status NOT IN ('resolved','closed')),
		       count(t.id) FILTER (WHERE t.status NOT IN ('resolved','closed') AND t.priority = 'urgent')
		FROM users u
		LEFT JOIN assignments a ON a.technician_id = u.id AND a.status = 'active'
		LEFT JOIN tickets t ON t.id = a.ticket_id
		WHERE u.role = 'technician' AND u.status = 'active'
		GROUP BY u.id ORDER BY 5 DESC, 4 DESC, u.name`)
	if err != nil {
		return fmt.Errorf("team load: %w", err)
	}
	defer rows.Close()
	items := []TechnicianLoad{}
	for rows.Next() {
		var l TechnicianLoad
		if err := rows.Scan(&l.ID, &l.Name, &l.Level, &l.ActiveCount, &l.UrgentCount); err != nil {
			return err
		}
		items = append(items, l)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

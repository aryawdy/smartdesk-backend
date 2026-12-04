package notification

import (
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
)

const (
	defaultLimit = 30
	maxLimit     = 100
)

type Handler struct {
	pool   *pgxpool.Pool
	tokens *auth.TokenIssuer
}

func NewHandler(pool *pgxpool.Pool, tokens *auth.TokenIssuer) *Handler {
	return &Handler{pool: pool, tokens: tokens}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/notifications", h.tokens.Authenticate()(h.list))
	mux.HandleFunc("POST /v1/notifications/{id}/read", h.tokens.Authenticate()(h.read))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	q := r.URL.Query()
	limit, offset := defaultLimit, 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return apperr.BadRequest("invalid_filter", "limit must be a positive integer")
		}
		limit = min(n, maxLimit)
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return apperr.BadRequest("invalid_filter", "offset must be a non-negative integer")
		}
		offset = n
	}
	unread := q.Get("unread") == "true"
	items, err := List(r.Context(), h.pool, p.UserID, unread, limit, offset)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items, "limit": limit, "offset": offset})
	return nil
}

func (h *Handler) read(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return apperr.BadRequest("invalid_id", "id must be a UUID")
	}
	if err := MarkRead(r.Context(), h.pool, p.UserID, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

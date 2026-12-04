package ticket

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
)

type Handler struct {
	svc    *Service
	tokens *auth.TokenIssuer
}

func NewHandler(svc *Service, tokens *auth.TokenIssuer) *Handler {
	return &Handler{svc: svc, tokens: tokens}
}

func (h *Handler) Register(mux *http.ServeMux) {
	any := h.tokens.Authenticate()
	mux.HandleFunc("POST /v1/tickets", h.tokens.Authenticate(domain.RoleCustomer)(h.create))
	mux.HandleFunc("GET /v1/tickets", any(h.list))
	mux.HandleFunc("GET /v1/tickets/{id}", any(h.get))
	mux.HandleFunc("PATCH /v1/tickets/{id}/status", any(h.changeStatus))
	mux.HandleFunc("POST /v1/tickets/{id}/escalate", h.tokens.Authenticate(domain.RoleTechnician, domain.RoleSupervisor)(h.escalate))
	mux.HandleFunc("POST /v1/tickets/{id}/assign", h.tokens.Authenticate(domain.RoleSupervisor)(h.assign))
	mux.HandleFunc("POST /v1/tickets/{id}/priority-override", h.tokens.Authenticate(domain.RoleSupervisor)(h.override))
	mux.HandleFunc("POST /v1/tickets/{id}/comments", any(h.comment))
	mux.HandleFunc("POST /v1/tickets/{id}/csat", h.tokens.Authenticate(domain.RoleCustomer)(h.csat))
}

func principal(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}

func pathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, apperr.BadRequest("invalid_id", "id must be a UUID")
	}
	return id, nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in CreateInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	d, replayed, err := h.svc.Create(r.Context(), principal(r), r.Header.Get("Idempotency-Key"), in)
	if err != nil {
		return err
	}
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	httpx.JSON(w, http.StatusCreated, d)
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	f, err := parseListFilter(r)
	if err != nil {
		return err
	}
	page, err := h.svc.List(r.Context(), principal(r), f)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, page)
	return nil
}

func parseListFilter(r *http.Request) (ListFilter, error) {
	q := r.URL.Query()
	var f ListFilter
	if v := q.Get("status"); v != "" {
		for _, s := range strings.Split(v, ",") {
			st := domain.Status(strings.TrimSpace(s))
			if !st.Valid() {
				return f, apperr.BadRequest("invalid_filter", "unknown status "+strconv.Quote(string(st)))
			}
			f.Statuses = append(f.Statuses, st)
		}
	}
	if v := q.Get("priority"); v != "" {
		f.Priority = domain.Priority(v)
		if !f.Priority.Valid() {
			return f, apperr.BadRequest("invalid_filter", "unknown priority")
		}
	}
	if v := q.Get("needs_review"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return f, apperr.BadRequest("invalid_filter", "needs_review must be true or false")
		}
		f.NeedsReview = &b
	}
	if v := q.Get("unassigned"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return f, apperr.BadRequest("invalid_filter", "unassigned must be true or false")
		}
		f.Unassigned = b
	}
	var err error
	if f.Limit, err = intParam(q.Get("limit")); err != nil {
		return f, apperr.BadRequest("invalid_filter", "limit must be a non-negative integer")
	}
	if f.Offset, err = intParam(q.Get("offset")); err != nil {
		return f, apperr.BadRequest("invalid_filter", "offset must be a non-negative integer")
	}
	return f, nil
}

func intParam(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, strconv.ErrSyntax
	}
	return n, nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := h.svc.Get(r.Context(), principal(r), id)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) changeStatus(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in StatusInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	d, err := h.svc.ChangeStatus(r.Context(), principal(r), id, in)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, d)
	return nil
}

type escalateBody struct {
	Reason          string `json:"reason"`
	ExpectedVersion int    `json:"expected_version"`
}

func (h *Handler) escalate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in escalateBody
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	d, err := h.svc.ChangeStatus(r.Context(), principal(r), id, StatusInput{
		Status: domain.StatusEscalated, ExpectedVersion: in.ExpectedVersion, Note: in.Reason})
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) assign(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in AssignInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	d, err := h.svc.Assign(r.Context(), principal(r), id, in)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, d)
	return nil
}

func (h *Handler) override(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in OverrideInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	d, err := h.svc.OverridePriority(r.Context(), principal(r), id, in)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, d)
	return nil
}

type commentBody struct {
	Body string `json:"body"`
}

func (h *Handler) comment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in commentBody
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	c, err := h.svc.AddComment(r.Context(), principal(r), id, in.Body)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusCreated, c)
	return nil
}

func (h *Handler) csat(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in CSATInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := h.svc.SubmitCSAT(r.Context(), principal(r), id, in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusCreated)
	return nil
}

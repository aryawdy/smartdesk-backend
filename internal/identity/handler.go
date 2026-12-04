package identity

import (
	"net/http"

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
	mux.HandleFunc("POST /v1/auth/register", httpx.Wrap(h.register))
	mux.HandleFunc("POST /v1/auth/login", httpx.Wrap(h.login))
	mux.HandleFunc("POST /v1/auth/refresh", httpx.Wrap(h.refresh))
	mux.HandleFunc("POST /v1/auth/logout", httpx.Wrap(h.logout))
	mux.HandleFunc("GET /v1/me", h.tokens.Authenticate()(h.me))
	mux.HandleFunc("POST /v1/devices/push-token", h.tokens.Authenticate()(h.pushToken))
}

type refreshBody struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) error {
	var in RegisterInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	s, err := h.svc.Register(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusCreated, s)
	return nil
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) error {
	var in LoginInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	s, err := h.svc.Login(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, s)
	return nil
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) error {
	var in refreshBody
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.RefreshToken == "" {
		return apperr.BadRequest("invalid_body", "refresh_token is required")
	}
	s, err := h.svc.Refresh(r.Context(), in.RefreshToken)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, s)
	return nil
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) error {
	var in refreshBody
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := h.svc.Logout(r.Context(), in.RefreshToken); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	u, err := h.svc.Me(r.Context(), p.UserID)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, u)
	return nil
}

func (h *Handler) pushToken(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	var in PushTokenInput
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := h.svc.RegisterPushToken(r.Context(), p.UserID, in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

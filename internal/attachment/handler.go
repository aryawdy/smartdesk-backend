package attachment

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/httpx"
)

// multipartOverhead leaves room for form boundaries around the file itself.
const multipartOverhead = 1 << 20

type Handler struct {
	svc    *Service
	tokens *auth.TokenIssuer
}

func NewHandler(svc *Service, tokens *auth.TokenIssuer) *Handler {
	return &Handler{svc: svc, tokens: tokens}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/tickets/{id}/attachments", h.tokens.Authenticate()(h.upload))
	mux.HandleFunc("GET /v1/attachments/{id}/url", h.tokens.Authenticate()(h.url))
	// Authorized by the signed URL itself, so no bearer token is needed
	// (image widgets on mobile cannot always send headers).
	mux.HandleFunc("GET /v1/files/{id}", httpx.Wrap(h.download))
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	ticketID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return apperr.BadRequest("invalid_id", "id must be a UUID")
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.svc.maxBytes+multipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return apperr.BadRequest("invalid_upload", "multipart/form-data body is required")
	}

	// Fields may arrive in any order; "kind" is tiny so keep it, stream "file".
	var kind string
	for {
		part, err := reader.NextPart()
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				return apperr.New(http.StatusRequestEntityTooLarge, "file_too_large", "upload is too large")
			}
			return apperr.BadRequest("missing_file", "a 'file' field is required")
		}
		switch part.FormName() {
		case "kind":
			b := make([]byte, 16)
			n, _ := part.Read(b)
			kind = string(b[:n])
		case "file":
			meta, err := h.svc.Upload(r.Context(), p, ticketID, kind, part.FileName(), part)
			if err != nil {
				return err
			}
			httpx.JSON(w, http.StatusCreated, meta)
			return nil
		}
	}
}

func (h *Handler) url(w http.ResponseWriter, r *http.Request) error {
	p, _ := auth.FromContext(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return apperr.BadRequest("invalid_id", "id must be a UUID")
	}
	url, exp, err := h.svc.SignedURL(r.Context(), p, id)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"url": url, "expires_at": exp})
	return nil
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return apperr.BadRequest("invalid_id", "id must be a UUID")
	}
	meta, f, err := h.svc.Open(r.Context(), id, r.URL.Query().Get("exp"), r.URL.Query().Get("sig"))
	if err != nil {
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", meta.Mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

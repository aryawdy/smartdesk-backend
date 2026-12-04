// Package attachment stores ticket images (screenshots, work proof) and hands
// out short-lived signed download URLs.
package attachment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/domain"
	"github.com/aryawdy/smartdesk-backend/internal/platform/apperr"
	"github.com/aryawdy/smartdesk-backend/internal/platform/auth"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/internal/ticket"
)

const (
	KindReport = "report" // customer's screenshots / files
	KindProof  = "proof"  // technician's work evidence

	maxProofPerTicket  = 3
	maxReportPerTicket = 5
	maxFilenameLen     = 100
)

var allowedMime = map[string]string{"image/png": ".png", "image/jpeg": ".jpg"}

// Storage abstracts where file bytes live (local disk now, object storage later).
type Storage interface {
	Put(ctx context.Context, key string, r io.Reader) error
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Delete(ctx context.Context, key string) error
}

type Meta struct {
	ID        uuid.UUID `json:"id"`
	TicketID  uuid.UUID `json:"ticket_id"`
	Kind      string    `json:"kind"`
	Filename  string    `json:"filename"`
	Mime      string    `json:"mime"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
	objectKey string
}

type Service struct {
	pool       *pgxpool.Pool
	store      Storage
	maxBytes   int64
	signingKey []byte
	urlTTL     time.Duration
	now        func() time.Time
}

func NewService(pool *pgxpool.Pool, store Storage, maxBytes int64, secret string, urlTTL time.Duration) *Service {
	key := sha256.Sum256([]byte("attachment-url:" + secret))
	return &Service{pool: pool, store: store, maxBytes: maxBytes, signingKey: key[:], urlTTL: urlTTL, now: time.Now}
}

// Upload validates the file by content (not by client-declared type), stores
// it and records its metadata.
func (s *Service) Upload(ctx context.Context, actor auth.Principal, ticketID uuid.UUID, kind, filename string, r io.Reader) (Meta, error) {
	if kind == "" {
		kind = KindReport
		if actor.Role != domain.RoleCustomer {
			kind = KindProof
		}
	}
	switch {
	case kind != KindReport && kind != KindProof:
		return Meta{}, apperr.BadRequest("invalid_kind", "kind must be report or proof")
	case kind == KindProof && actor.Role == domain.RoleCustomer:
		return Meta{}, apperr.Forbidden("customers can only upload report attachments")
	case kind == KindReport && actor.Role != domain.RoleCustomer:
		return Meta{}, apperr.Forbidden("staff can only upload proof attachments")
	}

	access, err := ticket.LoadAccess(ctx, s.pool, ticketID)
	if err != nil {
		return Meta{}, err
	}
	if !access.CanView(actor.UserID, actor.Role) {
		return Meta{}, apperr.NotFound("ticket")
	}
	if access.Status == domain.StatusClosed {
		return Meta{}, apperr.Unprocessable("ticket_closed", "closed tickets cannot receive attachments")
	}

	data, err := io.ReadAll(io.LimitReader(r, s.maxBytes+1))
	if err != nil {
		return Meta{}, apperr.BadRequest("invalid_upload", "could not read the uploaded file")
	}
	if int64(len(data)) > s.maxBytes {
		return Meta{}, apperr.New(http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("file exceeds %d MB", s.maxBytes>>20))
	}
	if len(data) == 0 {
		return Meta{}, apperr.BadRequest("empty_file", "file is empty")
	}
	mime := http.DetectContentType(data)
	ext, ok := allowedMime[mime]
	if !ok {
		return Meta{}, apperr.New(http.StatusUnsupportedMediaType, "unsupported_type", "only PNG and JPG images are allowed")
	}

	id := uuid.New()
	key := fmt.Sprintf("%s/%s%s", ticketID, id, ext)
	if err := s.store.Put(ctx, key, bytes.NewReader(data)); err != nil {
		return Meta{}, fmt.Errorf("store file: %w", err)
	}
	meta := Meta{ID: id, TicketID: ticketID, Kind: kind, Filename: cleanFilename(filename, ext),
		Mime: mime, SizeBytes: int64(len(data)), objectKey: key}

	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock the ticket so concurrent uploads cannot exceed the per-ticket limits.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM tickets WHERE id = $1 FOR UPDATE`, ticketID); err != nil {
			return fmt.Errorf("lock ticket: %w", err)
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM attachments WHERE ticket_id = $1 AND kind = $2`,
			ticketID, kind).Scan(&count); err != nil {
			return fmt.Errorf("count attachments: %w", err)
		}
		limit := maxReportPerTicket
		if kind == KindProof {
			limit = maxProofPerTicket
		}
		if count >= limit {
			return apperr.Unprocessable("attachment_limit", fmt.Sprintf("at most %d %s files per ticket", limit, kind))
		}
		return tx.QueryRow(ctx, `
			INSERT INTO attachments (id, ticket_id, uploader_id, kind, filename, mime, size_bytes, object_key)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING created_at`,
			id, ticketID, actor.UserID, kind, meta.Filename, mime, meta.SizeBytes, key).Scan(&meta.CreatedAt)
	})
	if err != nil {
		// Do not leave an orphan file behind when the row was rejected.
		_ = s.store.Delete(context.WithoutCancel(ctx), key)
		return Meta{}, err
	}
	return meta, nil
}

// SignedURL returns a time-limited relative URL for downloading the file.
func (s *Service) SignedURL(ctx context.Context, actor auth.Principal, id uuid.UUID) (string, time.Time, error) {
	meta, err := s.load(ctx, id)
	if err != nil {
		return "", time.Time{}, err
	}
	access, err := ticket.LoadAccess(ctx, s.pool, meta.TicketID)
	if err != nil {
		return "", time.Time{}, err
	}
	if !access.CanView(actor.UserID, actor.Role) {
		return "", time.Time{}, apperr.NotFound("attachment")
	}
	exp := s.now().Add(s.urlTTL)
	url := fmt.Sprintf("/v1/files/%s?exp=%d&sig=%s", id, exp.Unix(), s.sign(id, exp.Unix()))
	return url, exp, nil
}

// Open verifies a signed URL and opens the file for streaming.
func (s *Service) Open(ctx context.Context, id uuid.UUID, expUnix, sig string) (Meta, io.ReadSeekCloser, error) {
	exp, err := strconv.ParseInt(expUnix, 10, 64)
	if err != nil || !hmac.Equal([]byte(sig), []byte(s.sign(id, exp))) {
		return Meta{}, nil, apperr.Forbidden("invalid download link")
	}
	if s.now().Unix() > exp {
		return Meta{}, nil, apperr.New(http.StatusGone, "link_expired", "download link has expired")
	}
	meta, err := s.load(ctx, id)
	if err != nil {
		return Meta{}, nil, err
	}
	f, err := s.store.Open(ctx, meta.objectKey)
	if err != nil {
		return Meta{}, nil, fmt.Errorf("open file: %w", err)
	}
	return meta, f, nil
}

func (s *Service) load(ctx context.Context, id uuid.UUID) (Meta, error) {
	m := Meta{ID: id}
	err := s.pool.QueryRow(ctx, `
		SELECT ticket_id, kind, filename, mime, size_bytes, object_key, created_at
		FROM attachments WHERE id = $1`, id).
		Scan(&m.TicketID, &m.Kind, &m.Filename, &m.Mime, &m.SizeBytes, &m.objectKey, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Meta{}, apperr.NotFound("attachment")
	}
	if err != nil {
		return Meta{}, fmt.Errorf("load attachment: %w", err)
	}
	return m, nil
}

func (s *Service) sign(id uuid.UUID, exp int64) string {
	mac := hmac.New(sha256.New, s.signingKey)
	fmt.Fprintf(mac, "%s|%d", id, exp)
	return hex.EncodeToString(mac.Sum(nil))
}

// cleanFilename keeps only a safe display name; the stored key never uses it.
func cleanFilename(name, ext string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '"' {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == "/" {
		return "upload" + ext
	}
	if utf8.RuneCountInString(name) > maxFilenameLen {
		name = string([]rune(name)[:maxFilenameLen])
	}
	return name
}

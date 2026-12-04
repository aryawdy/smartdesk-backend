// Package identity covers users, sessions (login / refresh rotation / logout)
// and device push tokens.
package identity

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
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
)

const minPasswordLen = 8

type User struct {
	ID     uuid.UUID   `json:"id"`
	Name   string      `json:"name"`
	Email  string      `json:"email"`
	Role   domain.Role `json:"role"`
	Level  *string     `json:"level"`
	Skills []string    `json:"skills"`
}

type Session struct {
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	User             User      `json:"user"`
}

type Service struct {
	pool       *pgxpool.Pool
	tokens     *auth.TokenIssuer
	refreshTTL time.Duration
	now        func() time.Time
	// dummyHash lets Login spend the same time for unknown emails, so response
	// timing does not reveal which emails are registered.
	dummyHash string
}

func NewService(pool *pgxpool.Pool, tokens *auth.TokenIssuer, refreshTTL time.Duration) (*Service, error) {
	dummy, err := auth.HashPassword("not-a-real-password")
	if err != nil {
		return nil, fmt.Errorf("prepare dummy hash: %w", err)
	}
	return &Service{pool: pool, tokens: tokens, refreshTTL: refreshTTL, now: time.Now, dummyHash: dummy}, nil
}

var errInvalidCredentials = apperr.Unauthorized("invalid email or password")

type RegisterInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

// Register creates a customer account. Staff accounts are provisioned by
// administrators on the web portal, never through the mobile app.
func (s *Service) Register(ctx context.Context, in RegisterInput) (Session, error) {
	name := strings.TrimSpace(in.Name)
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return Session{}, err
	}
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return Session{}, apperr.BadRequest("invalid_name", "name is required (max 100 characters)")
	}
	if utf8.RuneCountInString(in.Password) < minPasswordLen {
		return Session{}, apperr.BadRequest("weak_password", fmt.Sprintf("password must be at least %d characters", minPasswordLen))
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return Session{}, fmt.Errorf("hash password: %w", err)
	}
	u := User{Name: name, Email: email, Role: domain.RoleCustomer, Skills: []string{}}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO users (name, email, password_hash, role) VALUES ($1, $2, $3, 'customer')
		RETURNING id`, name, email, hash).Scan(&u.ID)
	if db.IsUniqueViolation(err) {
		return Session{}, apperr.Conflict("email_taken", "email is already registered")
	}
	if err != nil {
		return Session{}, fmt.Errorf("insert user: %w", err)
	}
	return s.newSession(ctx, s.pool, u, uuid.New())
}

type LoginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Service) Login(ctx context.Context, in LoginInput) (Session, error) {
	email := strings.ToLower(strings.TrimSpace(in.Email))
	var (
		u      User
		hash   string
		status string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, email, role, level, skills, password_hash, status
		FROM users WHERE lower(email) = $1`, email).
		Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Level, &u.Skills, &hash, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		auth.CheckPassword(s.dummyHash, in.Password)
		return Session{}, errInvalidCredentials
	}
	if err != nil {
		return Session{}, fmt.Errorf("find user: %w", err)
	}
	if !auth.CheckPassword(hash, in.Password) || status != "active" {
		return Session{}, errInvalidCredentials
	}
	return s.newSession(ctx, s.pool, u, uuid.New())
}

// Refresh rotates the refresh token. Presenting an already-used token is
// treated as theft: the whole token family is revoked.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (Session, error) {
	var session Session
	revokedFamily := false
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			id, userID, familyID uuid.UUID
			expiresAt            time.Time
			revokedAt            *time.Time
		)
		err := tx.QueryRow(ctx, `
			SELECT id, user_id, family_id, expires_at, revoked_at
			FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`,
			auth.HashRefreshToken(refreshToken)).Scan(&id, &userID, &familyID, &expiresAt, &revokedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Unauthorized("invalid refresh token")
		}
		if err != nil {
			return fmt.Errorf("find refresh token: %w", err)
		}
		if revokedAt != nil {
			revokedFamily = true
			return nil // commit the family revocation below, then report the error
		}
		if !s.now().Before(expiresAt) {
			return apperr.Unauthorized("refresh token expired")
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1`, id); err != nil {
			return fmt.Errorf("revoke used token: %w", err)
		}
		var u User
		var status string
		err = tx.QueryRow(ctx, `
			SELECT id, name, email, role, level, skills, status FROM users WHERE id = $1`, userID).
			Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Level, &u.Skills, &status)
		if err != nil {
			return fmt.Errorf("load user: %w", err)
		}
		if status != "active" {
			return apperr.Unauthorized("account is inactive")
		}
		session, err = s.newSession(ctx, tx, u, familyID)
		return err
	})
	if err != nil {
		return Session{}, err
	}
	if revokedFamily {
		if err := s.revokeFamilyOf(ctx, refreshToken); err != nil {
			return Session{}, err
		}
		return Session{}, apperr.Unauthorized("refresh token already used; sign in again")
	}
	return session, nil
}

// Logout revokes the whole session (token family) of the given refresh token.
// It succeeds for unknown tokens so clients can always clear local state.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	return s.revokeFamilyOf(ctx, refreshToken)
}

func (s *Service) revokeFamilyOf(ctx context.Context, refreshToken string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE revoked_at IS NULL AND family_id IN (
			SELECT family_id FROM refresh_tokens WHERE token_hash = $1)`,
		auth.HashRefreshToken(refreshToken))
	if err != nil {
		return fmt.Errorf("revoke token family: %w", err)
	}
	return nil
}

func (s *Service) Me(ctx context.Context, userID uuid.UUID) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, email, role, level, skills FROM users WHERE id = $1 AND status = 'active'`, userID).
		Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Level, &u.Skills)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, apperr.NotFound("user")
	}
	if err != nil {
		return User{}, fmt.Errorf("load user: %w", err)
	}
	return u, nil
}

type PushTokenInput struct {
	Token    string `json:"token"`
	Platform string `json:"platform"`
}

// RegisterPushToken binds a device token to the caller. A token moves to the
// latest user who registers it (shared devices, re-login).
func (s *Service) RegisterPushToken(ctx context.Context, userID uuid.UUID, in PushTokenInput) error {
	token := strings.TrimSpace(in.Token)
	if token == "" || len(token) > 4096 {
		return apperr.BadRequest("invalid_token", "token is required")
	}
	if in.Platform != "android" && in.Platform != "ios" {
		return apperr.BadRequest("invalid_platform", "platform must be android or ios")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO device_tokens (user_id, token, platform) VALUES ($1, $2, $3)
		ON CONFLICT (token) DO UPDATE
		SET user_id = EXCLUDED.user_id, platform = EXCLUDED.platform, updated_at = now()`,
		userID, token, in.Platform)
	if err != nil {
		return fmt.Errorf("upsert device token: %w", err)
	}
	return nil
}

func (s *Service) newSession(ctx context.Context, q db.DBTX, u User, familyID uuid.UUID) (Session, error) {
	access, accessExp, err := s.tokens.Issue(u.ID, u.Role)
	if err != nil {
		return Session{}, fmt.Errorf("issue access token: %w", err)
	}
	refresh, hash, err := auth.NewRefreshToken()
	if err != nil {
		return Session{}, fmt.Errorf("generate refresh token: %w", err)
	}
	refreshExp := s.now().Add(s.refreshTTL)
	_, err = q.Exec(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)`,
		u.ID, familyID, hash, refreshExp)
	if err != nil {
		return Session{}, fmt.Errorf("store refresh token: %w", err)
	}
	if u.Skills == nil {
		u.Skills = []string{}
	}
	return Session{AccessToken: access, AccessExpiresAt: accessExp,
		RefreshToken: refresh, RefreshExpiresAt: refreshExp, User: u}, nil
}

func normalizeEmail(raw string) (string, error) {
	addr, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || addr.Name != "" || len(addr.Address) > 254 {
		return "", apperr.BadRequest("invalid_email", "a valid email is required")
	}
	return strings.ToLower(addr.Address), nil
}

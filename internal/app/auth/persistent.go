package adminauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/security"
	"strings"
)

type Persistent struct {
	base     Service
	admins   domain.AdminRepository
	sessions domain.RefreshSessionRepository
	tokens   *security.TokenIssuer
}

func NewPersistent(a domain.AdminRepository, p PasswordVerifier, t *security.TokenIssuer, s domain.RefreshSessionRepository) *Persistent {
	return &Persistent{NewService(a, p, t), a, s, t}
}
func hash(raw string) string { b := sha256.Sum256([]byte(raw)); return hex.EncodeToString(b[:]) }
func (s *Persistent) Login(ctx context.Context, c LoginCommand) (Session, error) {
	c.Username = strings.TrimSpace(c.Username)
	a, e := s.admins.ByUsername(ctx, c.Username)
	if e == nil && !a.Active {
		return Session{}, ErrInvalidCredentials
	}
	v, e := s.base.Login(ctx, c)
	if e != nil {
		return v, e
	}
	claims, e := s.tokens.Verify(v.RefreshToken, security.RefreshToken)
	if e != nil {
		return Session{}, e
	}
	e = s.sessions.Create(ctx, domain.RefreshSession{UserID: claims.Subject, SessionKey: claims.SessionKey, TokenHash: hash(v.RefreshToken), ExpiresAt: v.RefreshExpiresAt})
	return v, e
}
func (s *Persistent) Refresh(ctx context.Context, raw string) (Session, error) {
	c, e := s.tokens.Verify(raw, security.RefreshToken)
	if e != nil || c.Principal != security.AdminPrincipal {
		return Session{}, ErrInvalidCredentials
	}
	admins, ok := s.admins.(interface {
		ByID(context.Context, string) (domain.Admin, error)
	})
	if !ok {
		return Session{}, ErrInvalidCredentials
	}
	a, e := admins.ByID(ctx, c.Subject)
	if e != nil {
		if errors.Is(e, domain.ErrNotFound) {
			return Session{}, ErrInvalidCredentials
		}
		return Session{}, e
	}
	if !a.Active {
		return Session{}, ErrInvalidCredentials
	}
	v, e := s.tokens.IssueForSession(c.Subject, security.AdminPrincipal, c.SessionKey)
	if e != nil {
		return Session{}, e
	}
	e = s.sessions.Rotate(ctx, hash(raw), domain.RefreshSession{UserID: c.Subject, SessionKey: v.SessionKey, TokenHash: hash(v.RefreshToken), ExpiresAt: v.RefreshExpiresAt})
	if errors.Is(e, domain.ErrNotFound) {
		return Session{}, ErrInvalidCredentials
	}
	return Session{AccessToken: v.AccessToken, RefreshToken: v.RefreshToken, AccessExpiresAt: v.AccessExpiresAt, RefreshExpiresAt: v.RefreshExpiresAt}, e
}
func (s *Persistent) Logout(ctx context.Context, id, raw string) error {
	c, e := s.tokens.Verify(raw, security.RefreshToken)
	if e != nil || c.Principal != security.AdminPrincipal || c.Subject != id {
		return ErrInvalidCredentials
	}
	return s.sessions.Revoke(ctx, id, hash(raw))
}

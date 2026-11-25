// Package identity verifies both principal types and their live server sessions.
package identity

import (
	"context"
	"errors"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/security"
	"time"
)

type Admins interface {
	ByID(context.Context, string) (domain.Admin, error)
}
type Sessions interface {
	Active(context.Context, string, string) (bool, error)
}
type Service struct {
	tokens                      *security.TokenIssuer
	users                       domain.UserRepository
	admins                      Admins
	usersessions, adminsessions Sessions
}

func New(t *security.TokenIssuer, u domain.UserRepository, a Admins, us, as Sessions) *Service {
	return &Service{t, u, a, us, as}
}

var ErrUnauthorized = errors.New("authentication required")

func (s *Service) VerifyAccess(ctx context.Context, raw string) (domain.Principal, time.Time, error) {
	return s.verify(ctx, raw, true)
}
func (s *Service) VerifyLogoutAccess(ctx context.Context, raw string) (domain.Principal, time.Time, error) {
	return s.verify(ctx, raw, false)
}
func (s *Service) verify(ctx context.Context, raw string, checkSession bool) (domain.Principal, time.Time, error) {
	c, e := s.tokens.Verify(raw, security.AccessToken)
	if e != nil {
		return domain.Principal{}, time.Time{}, ErrUnauthorized
	}
	p := domain.Principal{ID: c.Subject, Kind: string(c.Principal), SessionKey: c.SessionKey}
	var allowed bool
	if p.Kind == "user" {
		if _, e = s.users.ByID(ctx, p.ID); e != nil {
			if errors.Is(e, domain.ErrNotFound) {
				return p, time.Time{}, ErrUnauthorized
			}
			return p, time.Time{}, e
		}
		allowed, e = s.usersessions.Active(ctx, p.ID, c.SessionKey)
	} else if p.Kind == "admin" {
		a, err := s.admins.ByID(ctx, p.ID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return p, time.Time{}, ErrUnauthorized
			}
			return p, time.Time{}, err
		}
		if !a.Active {
			return p, time.Time{}, ErrUnauthorized
		}
		allowed, e = s.adminsessions.Active(ctx, p.ID, c.SessionKey)
	}
	if e != nil {
		return p, time.Time{}, e
	}
	if checkSession && !allowed {
		return p, time.Time{}, ErrUnauthorized
	}
	return p, c.ExpiresAt.Time, nil
}
func (s *Service) State(ctx context.Context, p domain.Principal) (domain.User, error) {
	if p.Kind != "user" {
		return domain.User{}, domain.ErrForbidden
	}
	u, e := s.users.ByID(ctx, p.ID)
	u.PasswordHash = ""
	return u, e
}

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kungrem23/pulse-backend/internal/domain"
)

// Parameter and result column order follow the repository contract.
// The Go code scans results positionally.
// Time checks use the actual database clock, including after lock waits.
const (
	// Params: $1 user_id, $2 token_hash, $3 expires_at.
	// Inserts a refresh_sessions row. Returns one row: id (UUID as text).
	createRefreshSessionQuery = `
INSERT INTO refresh_sessions (user_id, token_hash, expires_at, session_key)
VALUES ($1::uuid, $2, $3, $4)
RETURNING id::text
`

	// Params: $1 token_hash, $2 user_id.
	// Returns zero or one row: id (UUID as text) of the session with this hash
	// owned by this user that is not revoked and not expired.
	// Must lock the row (FOR UPDATE) and keep "revoked_at IS NULL" in WHERE:
	// a concurrent rotation then waits and finds no row after the first commits.
	lockActiveRefreshSessionQuery = `
WITH locked_session AS MATERIALIZED (
    SELECT id, revoked_at, expires_at FROM refresh_sessions
    WHERE token_hash = $1 AND user_id = $2::uuid
    FOR UPDATE
)
SELECT id::text FROM locked_session
WHERE revoked_at IS NULL AND expires_at > clock_timestamp()
`

	// Params: $1 old session id, $2 new session id.
	// Marks the old session revoked now and sets replaced_by to the new id.
	markRefreshSessionReplacedQuery = `
UPDATE refresh_sessions
SET revoked_at = clock_timestamp(), replaced_by = $2::uuid
WHERE id = $1::uuid AND revoked_at IS NULL
`

	// Params: $1 user_id, $2 token_hash.
	// Marks the user's session with this hash revoked now if it is not revoked yet.
	// Zero affected rows is fine.
	revokeRefreshSessionQuery = `
UPDATE refresh_sessions SET revoked_at = clock_timestamp()
WHERE user_id = $1::uuid AND token_hash = $2 AND revoked_at IS NULL
`
)

type RefreshSessionRepository struct {
	pool  *pgxpool.Pool
	admin bool
}

func NewRefreshSessionRepository(pool *pgxpool.Pool) *RefreshSessionRepository {
	return &RefreshSessionRepository{pool: pool}
}

func (r *RefreshSessionRepository) Create(ctx context.Context, session domain.RefreshSession) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = r.lockOwner(ctx, tx, session.UserID); err != nil {
		return err
	}
	var id string
	err = tx.QueryRow(ctx, r.query(createRefreshSessionQuery), session.UserID, session.TokenHash, session.ExpiresAt, session.SessionKey).Scan(&id)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (r *RefreshSessionRepository) Rotate(ctx context.Context, oldTokenHash string, next domain.RefreshSession) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("rotate refresh session: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err = r.lockOwner(ctx, tx, next.UserID); err != nil {
		return err
	}
	var oldID string
	err = tx.QueryRow(ctx, r.query(lockActiveRefreshSessionQuery), oldTokenHash, next.UserID).Scan(&oldID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || pgErrorCode(err) == invalidTextRepresentation {
			return fmt.Errorf("rotate refresh session: %w", domain.ErrNotFound)
		}
		return fmt.Errorf("rotate refresh session: lock: %w", err)
	}

	var newID string
	err = tx.QueryRow(ctx, r.query(createRefreshSessionQuery), next.UserID, next.TokenHash, next.ExpiresAt, next.SessionKey).Scan(&newID)
	if err != nil {
		return fmt.Errorf("rotate refresh session: insert: %w", err)
	}
	if _, err := tx.Exec(ctx, r.query(markRefreshSessionReplacedQuery), oldID, newID); err != nil {
		return fmt.Errorf("rotate refresh session: revoke old: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("rotate refresh session: commit: %w", err)
	}
	return nil
}

func (r *RefreshSessionRepository) Revoke(ctx context.Context, userID, tokenHash string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = r.lockOwner(ctx, tx, userID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, r.query(`UPDATE refresh_sessions SET revoked_at=clock_timestamp() WHERE user_id=$1::uuid AND revoked_at IS NULL AND (token_hash=$2 OR session_key IN (SELECT session_key FROM refresh_sessions WHERE user_id=$1::uuid AND token_hash=$2 AND session_key<>''))`), userID, tokenHash); err != nil {
		return err
	}
	if !r.admin {
		if _, err = tx.Exec(ctx, `UPDATE push_subscriptions SET revoked_at=clock_timestamp() WHERE user_id=$1::uuid AND revoked_at IS NULL AND session_key IN (SELECT session_key FROM refresh_sessions WHERE user_id=$1::uuid AND token_hash=$2)`, userID, tokenHash); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func NewAdminRefreshSessionRepository(pool *pgxpool.Pool) *RefreshSessionRepository {
	return &RefreshSessionRepository{pool: pool, admin: true}
}
func (r *RefreshSessionRepository) query(q string) string {
	if r.admin {
		return strings.ReplaceAll(q, "refresh_sessions", "admin_refresh_sessions")
	}
	return q
}
func (r *RefreshSessionRepository) Active(ctx context.Context, user, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	var active bool
	err := r.pool.QueryRow(ctx, r.query(`SELECT EXISTS(SELECT 1 FROM refresh_sessions WHERE user_id=$1::uuid AND session_key=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp())`), user, key).Scan(&active)
	return active, err
}

func (r *RefreshSessionRepository) lockOwner(ctx context.Context, tx pgx.Tx, user string) error {
	table := "users"
	if r.admin {
		table = "admins"
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM `+table+` WHERE id=$1::uuid FOR UPDATE`, user).Scan(&id)
	return releaseError(err)
}

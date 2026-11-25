package postgres

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kungrem23/pulse-backend/internal/domain"
)

type AdminRepository struct{ pool *pgxpool.Pool }

func NewAdminRepository(pool *pgxpool.Pool) *AdminRepository { return &AdminRepository{pool} }
func (r *AdminRepository) ByUsername(ctx context.Context, name string) (domain.Admin, error) {
	var a domain.Admin
	err := r.pool.QueryRow(ctx, `SELECT id::text,username,password_hash,active FROM admins WHERE username=$1`, name).Scan(&a.ID, &a.Username, &a.PasswordHash, &a.Active)
	return a, releaseError(err)
}
func (r *AdminRepository) ByID(ctx context.Context, id string) (domain.Admin, error) {
	var a domain.Admin
	err := r.pool.QueryRow(ctx, `SELECT id::text,username,password_hash,active FROM admins WHERE id=$1::uuid`, id).Scan(&a.ID, &a.Username, &a.PasswordHash, &a.Active)
	return a, releaseError(err)
}
func (r *AdminRepository) Bootstrap(ctx context.Context, name, hash string) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO admins(username,password_hash) VALUES($1,$2)`, name, hash)
	return releaseError(err)
}

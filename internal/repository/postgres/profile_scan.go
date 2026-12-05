package postgres

import (
	"context"
	"github.com/kungrem23/pulse-backend/internal/domain"
)

// ScanProfiles is resumable: version/status are committed with each locked batch.
// Updates use the same users -> profiles order as Save, Swipe and admin actions.
func (r *ReleaseRepository) ScanProfiles(ctx context.Context) (int, error) {
	total := 0
	for {
		tx, e := r.pool.Begin(ctx)
		if e != nil {
			return total, e
		}
		rows, e := tx.Query(ctx, `SELECT u.id::text FROM users u JOIN profiles p ON p.user_id=u.id WHERE p.text_status='pending' OR p.text_policy_version<>$1 ORDER BY u.id LIMIT 100 FOR UPDATE OF u`, r.policy.Version())
		if e != nil {
			tx.Rollback(ctx)
			return total, e
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				break
			}
			ids = append(ids, id)
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			tx.Rollback(ctx)
			return total, e
		}
		for _, id := range ids {
			var a, b, c string
			e = tx.QueryRow(ctx, `SELECT name,city,bio FROM profiles WHERE user_id=$1::uuid FOR UPDATE`, id).Scan(&a, &b, &c)
			if e != nil {
				break
			}
			status := "approved"
			for _, text := range []string{a, b, c} {
				if err := r.policy.Check(text); err != nil {
					if err != domain.ErrContentRejected {
						tx.Rollback(ctx)
						return total, err
					}
					status = "rejected"
				}
			}
			_, e = tx.Exec(ctx, `UPDATE profiles SET text_status=$2,text_policy_version=$3 WHERE user_id=$1::uuid`, id, status, r.policy.Version())
			if e != nil {
				break
			}
		}
		if e != nil {
			tx.Rollback(ctx)
			return total, e
		}
		if e = tx.Commit(ctx); e != nil {
			return total, e
		}
		total += len(ids)
		if len(ids) == 0 {
			return total, nil
		}
	}
}

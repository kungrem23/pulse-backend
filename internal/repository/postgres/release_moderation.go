package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"strings"
)

func emitEvent(ctx context.Context, tx pgx.Tx, user *string, admin bool, kind, resource string, conversation *string, sequence *int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO outbox(user_id,admin_audience,type,resource_id,conversation_id,sequence) VALUES($1::uuid,$2,$3,$4::uuid,$5::uuid,$6)`, user, admin, kind, resource, conversation, sequence)
	return err
}
func emitNotification(ctx context.Context, tx pgx.Tx, user, kind, resource, title, body string, conversation *string, seq *int64) error {
	var notificationID string
	err := tx.QueryRow(ctx, `INSERT INTO notifications(user_id,type,resource_id,title,body) VALUES($1::uuid,$2,$3::uuid,$4,$5) RETURNING id::text`, user, kind, resource, title, body).Scan(&notificationID)
	if err != nil {
		return err
	}
	if kind == "admin.notification" {
		resource = notificationID
	}
	return emitEvent(ctx, tx, &user, false, kind, resource, conversation, seq)
}
func (r *ReleaseRepository) CreateReport(ctx context.Context, c domain.Report) (domain.Report, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, lockSwipeUsersQuery, []string{c.FromUserID, c.ToUserID}); err != nil {
		return c, releaseError(err)
	}
	var blocked bool
	if err = tx.QueryRow(ctx, `SELECT is_blocked FROM users WHERE id=$1::uuid`, c.FromUserID).Scan(&blocked); err != nil {
		return c, releaseError(err)
	}
	if blocked {
		return c, domain.ErrForbidden
	}
	var data []byte
	err = tx.QueryRow(ctx, `INSERT INTO reports(from_user_id,to_user_id,reason,comment) VALUES($1::uuid,$2::uuid,$3,$4) RETURNING to_jsonb(reports)`, c.FromUserID, c.ToUserID, c.Reason, c.Comment).Scan(&data)
	if err != nil {
		return c, releaseError(err)
	}
	if err = json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}
func (r *ReleaseRepository) Reports(ctx context.Context, status string, q domain.PageQuery) (domain.PageResult[domain.Report], error) {
	a, b := boundary(q)
	rows, err := r.pool.Query(ctx, `SELECT to_jsonb(r) FROM reports r WHERE ($1='' OR status=$1) AND ($2::timestamptz IS NULL OR (created_at,id)<($2::timestamptz,$3::uuid)) ORDER BY created_at DESC,id DESC LIMIT $4`, status, a, b, q.Limit+1)
	if err != nil {
		return domain.PageResult[domain.Report]{}, err
	}
	defer rows.Close()
	v := []domain.Report{}
	for rows.Next() {
		var data []byte
		var r domain.Report
		if err = rows.Scan(&data); err != nil {
			return domain.PageResult[domain.Report]{}, err
		}
		if err = json.Unmarshal(data, &r); err != nil {
			return domain.PageResult[domain.Report]{}, err
		}
		v = append(v, r)
	}
	return trimPage(v, q), rows.Err()
}
func activeAdmin(ctx context.Context, tx pgx.Tx, id string) error {
	var active bool
	if err := tx.QueryRow(ctx, `SELECT active FROM admins WHERE id=$1::uuid FOR SHARE`, id).Scan(&active); err != nil {
		return releaseError(err)
	}
	if !active {
		return domain.ErrForbidden
	}
	return nil
}
func (r *ReleaseRepository) applyAction(ctx context.Context, tx pgx.Tx, c domain.UserAction) error {
	if c.Principal.Kind != "admin" {
		return domain.ErrForbidden
	}
	if err := activeAdmin(ctx, tx, c.Principal.ID); err != nil {
		return err
	}
	var user string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1::uuid FOR UPDATE`, c.UserID).Scan(&user); err != nil {
		return releaseError(err)
	}
	switch c.Action {
	case "block":
		if _, err := tx.Exec(ctx, `UPDATE users SET is_blocked=true,updated_at=clock_timestamp() WHERE id=$1::uuid`, user); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_sessions SET revoked_at=clock_timestamp() WHERE user_id=$1::uuid AND revoked_at IS NULL`, user); err != nil {
			return err
		}
	case "unblock":
		if _, err := tx.Exec(ctx, `UPDATE users SET is_blocked=false,updated_at=clock_timestamp() WHERE id=$1::uuid`, user); err != nil {
			return err
		}
	case "hide", "unhide":
		if c.Action == "unhide" {
			var name, city, bio, status, version string
			if err := tx.QueryRow(ctx, `SELECT name,city,bio,text_status,text_policy_version FROM profiles WHERE user_id=$1::uuid FOR UPDATE`, user).Scan(&name, &city, &bio, &status, &version); err != nil {
				return releaseError(err)
			}
			if r.policy == nil {
				return domain.ErrForbidden
			}
			for _, v := range []string{name, city, bio} {
				if err := r.policy.Check(v); err != nil {
					return err
				}
			}
			if status != "approved" || version != r.policy.Version() {
				return domain.ErrConflict
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE profiles SET admin_hidden=$2,updated_at=clock_timestamp() WHERE user_id=$1::uuid`, user, c.Action == "hide")
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
	case "no_action", "user_warned":
	default:
		return domain.ErrValidation
	}
	reason := c.Reason
	if strings.TrimSpace(reason) == "" {
		reason = "Рассмотрение жалобы"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO admin_audit(admin_id,user_id,action,reason,report_id) VALUES($1::uuid,$2::uuid,$3,$4,$5::uuid)`, c.Principal.ID, user, c.Action, reason, c.ReportID); err != nil {
		return err
	}
	if c.Action != "no_action" {
		if err := emitNotification(ctx, tx, user, "admin.notification", user, "Сообщение администрации", "Откройте поддержку для уточнения решения", nil, nil); err != nil {
			return err
		}
	}
	return emitEvent(ctx, tx, &user, false, "account.changed", user, nil, nil)
}
func (r *ReleaseRepository) Action(ctx context.Context, c domain.UserAction) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = r.applyAction(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (r *ReleaseRepository) ProcessReport(ctx context.Context, c domain.ReportProcess) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Discover immutable target, lock user before report; all ProcessReport callers share this order.
	var target string
	if err = tx.QueryRow(ctx, `SELECT to_user_id::text FROM reports WHERE id=$1::uuid`, c.ReportID).Scan(&target); err != nil {
		return releaseError(err)
	}
	if _, err = tx.Exec(ctx, `SELECT id FROM users WHERE id=$1::uuid FOR UPDATE`, target); err != nil {
		return err
	}
	var status string
	if err = tx.QueryRow(ctx, `SELECT status FROM reports WHERE id=$1::uuid FOR UPDATE`, c.ReportID).Scan(&status); err != nil {
		return releaseError(err)
	}
	if status != "pending" {
		return domain.ErrConflict
	}
	action := map[string]string{"no_action": "no_action", "user_warned": "user_warned", "user_blocked": "block", "content_removed": "hide"}[c.Resolution]
	if err = r.applyAction(ctx, tx, domain.UserAction{Principal: c.Principal, UserID: target, Action: action, Reason: c.Comment, ReportID: &c.ReportID}); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE reports SET status=$2,resolution=$3,moderator_comment=$4,processed_by=$5::uuid,processed_at=clock_timestamp() WHERE id=$1::uuid`, c.ReportID, c.Status, c.Resolution, c.Comment, c.Principal.ID); err != nil {
		return releaseError(err)
	}
	return tx.Commit(ctx)
}
func (r *ReleaseRepository) Inspect(ctx context.Context, id string) (domain.AdminUserView, error) {
	var v domain.AdminUserView
	u, err := NewUserRepository(r.pool).ByID(ctx, id)
	if err != nil {
		return v, err
	}
	u.PasswordHash = ""
	v.User = u
	pr, err := NewProfileRepository(r.pool).ByUserID(ctx, id)
	if err == nil {
		v.Profile = &pr
	} else if !isMissing(err) {
		return v, err
	}
	if err = r.pool.QueryRow(ctx, `SELECT count(*) FROM reports WHERE to_user_id=$1::uuid`, id).Scan(&v.ReportCount); err != nil {
		return v, err
	}
	rows, err := r.pool.Query(ctx, `SELECT id::text,admin_id::text,action,reason,report_id::text,created_at FROM admin_audit WHERE user_id=$1::uuid ORDER BY created_at DESC,id DESC LIMIT 100`, id)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	v.Audit = []domain.Audit{}
	for rows.Next() {
		var a domain.Audit
		if err = rows.Scan(&a.ID, &a.AdminID, &a.Action, &a.Reason, &a.ReportID, &a.CreatedAt); err != nil {
			return v, err
		}
		v.Audit = append(v.Audit, a)
	}
	return v, rows.Err()
}
func (r *ReleaseRepository) Notify(ctx context.Context, p domain.Principal, user, title, body string) (string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err = activeAdmin(ctx, tx, p.ID); err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO notifications(user_id,type,resource_id,title,body) VALUES($1::uuid,'admin.notification',$1::uuid,$2,$3) RETURNING id::text`, user, title, body).Scan(&id)
	if err != nil {
		return "", releaseError(err)
	}
	if err = emitEvent(ctx, tx, &user, false, "admin.notification", id, nil, nil); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}
func (r *ReleaseRepository) Report(ctx context.Context, id string) (domain.Report, error) {
	var data []byte
	var v domain.Report
	err := r.pool.QueryRow(ctx, `SELECT to_jsonb(reports) FROM reports WHERE id=$1::uuid`, id).Scan(&data)
	if err != nil {
		return v, releaseError(err)
	}
	err = json.Unmarshal(data, &v)
	return v, err
}

func isMissing(err error) bool { return errors.Is(err, domain.ErrNotFound) }

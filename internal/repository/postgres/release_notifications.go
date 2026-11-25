package postgres

import (
	"context"
	"encoding/json"
	"github.com/kungrem23/pulse-backend/internal/domain"
)

func (r *ReleaseRepository) Notifications(ctx context.Context, user string, q domain.PageQuery) (domain.PageResult[domain.Notification], error) {
	a, b := boundary(q)
	rows, err := r.pool.Query(ctx, `SELECT to_jsonb(n) FROM notifications n JOIN users u ON u.id=n.user_id WHERE n.user_id=$1::uuid AND (NOT u.is_blocked OR n.type IN ('support.message','admin.notification')) AND ($2::timestamptz IS NULL OR (n.created_at,n.id)<($2::timestamptz,$3::uuid)) ORDER BY n.created_at DESC,n.id DESC LIMIT $4`, user, a, b, q.Limit+1)
	if err != nil {
		return domain.PageResult[domain.Notification]{}, err
	}
	defer rows.Close()
	v := []domain.Notification{}
	for rows.Next() {
		var data []byte
		var n domain.Notification
		if err = rows.Scan(&data); err != nil {
			return domain.PageResult[domain.Notification]{}, err
		}
		if err = json.Unmarshal(data, &n); err != nil {
			return domain.PageResult[domain.Notification]{}, err
		}
		v = append(v, n)
	}
	return trimPage(v, q), rows.Err()
}
func (r *ReleaseRepository) ReadNotification(ctx context.Context, user, id string) (domain.Notification, error) {
	var data []byte
	var n domain.Notification
	err := r.pool.QueryRow(ctx, `UPDATE notifications n SET read_at=COALESCE(read_at,clock_timestamp()) FROM users u WHERE n.id=$1::uuid AND n.user_id=$2::uuid AND u.id=n.user_id AND (NOT u.is_blocked OR n.type IN ('support.message','admin.notification')) RETURNING to_jsonb(n)`, id, user).Scan(&data)
	if err != nil {
		return n, releaseError(err)
	}
	err = json.Unmarshal(data, &n)
	return n, err
}
func (r *ReleaseRepository) Subscribe(ctx context.Context, user string, sessionKey string, c domain.SubscriptionInput) (domain.Subscription, error) {
	var s domain.Subscription
	err := r.pool.QueryRow(ctx, `INSERT INTO push_subscriptions(user_id,endpoint,p256dh,auth,session_key) VALUES($1::uuid,$2,$3,$4,$5) ON CONFLICT(endpoint) DO UPDATE SET session_key=EXCLUDED.session_key,user_id=EXCLUDED.user_id,p256dh=EXCLUDED.p256dh,auth=EXCLUDED.auth,revoked_at=NULL WHERE push_subscriptions.user_id=EXCLUDED.user_id OR push_subscriptions.revoked_at IS NOT NULL RETURNING id::text`, user, c.Endpoint, c.Keys.P256DH, c.Keys.Auth, sessionKey).Scan(&s.ID)
	if isMissing(releaseError(err)) {
		return s, domain.ErrConflict
	}
	if err != nil {
		return s, releaseError(err)
	}
	return s, nil
}
func (r *ReleaseRepository) Unsubscribe(ctx context.Context, user, id string) error {
	_, err := r.pool.Exec(ctx, `UPDATE push_subscriptions SET revoked_at=clock_timestamp() WHERE id=$1::uuid AND user_id=$2::uuid`, id, user)
	return err
}

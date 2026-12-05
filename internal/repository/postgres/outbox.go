package postgres

import (
	"context"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"time"
)

func (r *ReleaseRepository) Claim(ctx context.Context) ([]domain.Event, error) {
	rows, err := r.pool.Query(ctx, `WITH exhausted AS (UPDATE outbox SET completed_at=clock_timestamp(),lease_until=NULL,lease_token=NULL WHERE completed_at IS NULL AND attempts>=12 AND (lease_until IS NULL OR lease_until<clock_timestamp())), batch AS(SELECT event_id FROM outbox WHERE completed_at IS NULL AND attempts<12 AND available_at<=clock_timestamp() AND (lease_until IS NULL OR lease_until<clock_timestamp()) ORDER BY created_at,event_id LIMIT 16 FOR UPDATE SKIP LOCKED) UPDATE outbox o SET lease_until=clock_timestamp()+interval '60 seconds',lease_token=gen_random_uuid(),attempts=attempts+1 FROM batch b WHERE o.event_id=b.event_id RETURNING o.event_id::text,o.user_id::text,o.admin_audience,o.type,o.resource_id::text,o.conversation_id::text,o.sequence,o.created_at,o.lease_token::text,o.attempts,o.actor_id::text,o.actor_kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	v := []domain.Event{}
	for rows.Next() {
		e := domain.Event{Version: 1}
		if err = rows.Scan(&e.ID, &e.UserID, &e.AdminAudience, &e.Type, &e.ResourceID, &e.ConversationID, &e.Sequence, &e.CreatedAt, &e.LeaseToken, &e.Attempts, &e.ActorID, &e.ActorKind); err != nil {
			return nil, err
		}
		v = append(v, e)
	}
	return v, rows.Err()
}
func (r *ReleaseRepository) EventAllowed(ctx context.Context, e domain.Event) (bool, error) {
	if e.AdminAudience {
		return true, nil
	}
	if e.UserID == nil {
		return false, nil
	}
	var allowed bool
	err := r.pool.QueryRow(ctx, `SELECT (NOT is_blocked OR $2 IN ('support.message','admin.notification','account.changed')) FROM users WHERE id=$1::uuid`, *e.UserID, e.Type).Scan(&allowed)
	if isMissing(releaseError(err)) {
		return false, nil
	}
	return allowed, err
}
func (r *ReleaseRepository) Subscriptions(ctx context.Context, e domain.Event) ([]domain.Subscription, error) {
	if e.UserID == nil {
		return []domain.Subscription{}, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT s.id::text,s.user_id::text,s.endpoint,s.p256dh,s.auth FROM push_subscriptions s JOIN users u ON u.id=s.user_id WHERE s.user_id=$1::uuid AND s.revoked_at IS NULL AND EXISTS(SELECT 1 FROM refresh_sessions rs WHERE rs.user_id=s.user_id AND rs.session_key=s.session_key AND rs.revoked_at IS NULL AND rs.expires_at>clock_timestamp()) AND s.created_at<=$3 AND (NOT u.is_blocked OR $4 IN ('support.message','admin.notification')) AND NOT EXISTS(SELECT 1 FROM push_deliveries d WHERE d.event_id=$2::uuid AND d.subscription_id=s.id AND d.completed_at IS NOT NULL)`, *e.UserID, e.ID, e.CreatedAt, e.Type)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	v := []domain.Subscription{}
	for rows.Next() {
		var s domain.Subscription
		if err = rows.Scan(&s.ID, &s.UserID, &s.Endpoint, &s.P256DH, &s.Auth); err != nil {
			return nil, err
		}
		v = append(v, s)
	}
	return v, rows.Err()
}
func (r *ReleaseRepository) DeliveryDone(ctx context.Context, e domain.Event, id string) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO push_deliveries(event_id,subscription_id,completed_at) SELECT $1::uuid,$2::uuid,clock_timestamp() WHERE EXISTS(SELECT 1 FROM outbox WHERE event_id=$1::uuid AND lease_token=$3::uuid) ON CONFLICT(event_id,subscription_id) DO UPDATE SET completed_at=EXCLUDED.completed_at`, e.ID, id, e.LeaseToken)
	return err
}
func (r *ReleaseRepository) FinishEvent(ctx context.Context, e domain.Event, success bool) error {
	delay := time.Second * time.Duration(1<<min(e.Attempts, 10))
	_, err := r.pool.Exec(ctx, `UPDATE outbox SET completed_at=CASE WHEN $3 OR attempts>=12 THEN clock_timestamp() ELSE NULL END,available_at=clock_timestamp()+$4::interval,lease_until=NULL,lease_token=NULL WHERE event_id=$1::uuid AND lease_token=$2::uuid`, e.ID, e.LeaseToken, success, delay.String())
	return err
}
func (r *ReleaseRepository) RevokeSubscription(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `UPDATE push_subscriptions SET revoked_at=clock_timestamp() WHERE id=$1::uuid`, id)
	return err
}

func (r *ReleaseRepository) PendingRealtime(ctx context.Context) ([]domain.Event, error) {
	rows, err := r.pool.Query(ctx, `SELECT event_id::text,user_id::text,admin_audience,type,resource_id::text,conversation_id::text,sequence,created_at,actor_id::text,actor_kind FROM outbox WHERE realtime_at IS NULL ORDER BY created_at,event_id LIMIT 256`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	v := []domain.Event{}
	for rows.Next() {
		e := domain.Event{Version: 1}
		if err = rows.Scan(&e.ID, &e.UserID, &e.AdminAudience, &e.Type, &e.ResourceID, &e.ConversationID, &e.Sequence, &e.CreatedAt, &e.ActorID, &e.ActorKind); err != nil {
			return nil, err
		}
		v = append(v, e)
	}
	return v, rows.Err()
}
func (r *ReleaseRepository) RealtimeDone(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `UPDATE outbox SET realtime_at=clock_timestamp() WHERE event_id=$1::uuid`, id)
	return err
}

func (r *ReleaseRepository) SubscriptionAllowed(ctx context.Context, e domain.Event, s domain.Subscription) (bool, error) {
	var allowed bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM push_subscriptions s JOIN users u ON u.id=s.user_id WHERE s.id=$1::uuid AND s.user_id=$2::uuid AND s.revoked_at IS NULL AND EXISTS(SELECT 1 FROM refresh_sessions rs WHERE rs.user_id=s.user_id AND rs.session_key=s.session_key AND rs.revoked_at IS NULL AND rs.expires_at>clock_timestamp()) AND s.created_at<=$3 AND (NOT u.is_blocked OR $4 IN ('support.message','admin.notification')))`, s.ID, s.UserID, e.CreatedAt, e.Type).Scan(&allowed)
	return allowed, err
}

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kungrem23/pulse-backend/internal/domain"
)

type ReleaseRepository struct {
	pool   *pgxpool.Pool
	policy domain.TextPolicy
}

func NewReleaseRepository(pool *pgxpool.Pool, policy domain.TextPolicy) *ReleaseRepository {
	return &ReleaseRepository{pool, policy}
}

var _ domain.ReleaseRepository = (*ReleaseRepository)(nil)

func releaseError(err error) error {
	if err == nil {
		return nil
	}
	switch pgErrorCode(err) {
	case "23505":
		return domain.ErrConflict
	case "23503":
		return domain.ErrNotFound
	case "23514", "22P02":
		return domain.ErrValidation
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return fmt.Errorf("release storage: %w", err)
}
func boundary(q domain.PageQuery) (any, any) {
	if q.After == nil {
		return nil, nil
	}
	return q.After.CreatedAt, q.After.ID
}
func trimPage[T any](v []T, q domain.PageQuery) domain.PageResult[T] {
	more := len(v) > q.Limit
	if more {
		v = v[:q.Limit]
	}
	return domain.PageResult[T]{Items: v, HasMore: more}
}

// Immutable conversation links are discovered first, then locked in the shared order:
// users by UUID -> match -> conversation. Every state is rechecked under those locks.
type chatState struct {
	ID, Kind, Status                string
	MatchID, SupportID, Left, Right *string
	Blocked                         bool
}

func (r *ReleaseRepository) authorize(ctx context.Context, tx pgx.Tx, p domain.Principal, id string, write bool) (chatState, error) {
	var c chatState
	err := tx.QueryRow(ctx, `SELECT c.id::text,c.kind,c.status,c.match_id::text,c.support_user_id::text,m.person1_id::text,m.person2_id::text FROM conversations c LEFT JOIN matches m ON m.id=c.match_id WHERE c.id=$1::uuid`, id).Scan(&c.ID, &c.Kind, &c.Status, &c.MatchID, &c.SupportID, &c.Left, &c.Right)
	if err != nil {
		return c, releaseError(err)
	}
	if p.Kind == "admin" {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT active FROM admins WHERE id=$1::uuid`, p.ID).Scan(&active); err != nil || !active {
			return c, domain.ErrForbidden
		}
		if c.Kind != "support" {
			return c, domain.ErrForbidden
		}
	} else if p.Kind != "user" || (c.Kind == "support" && (c.SupportID == nil || *c.SupportID != p.ID)) || (c.Kind == "dating" && (*c.Left != p.ID && *c.Right != p.ID)) {
		return c, domain.ErrNotFound
	}
	ids := []string{}
	if c.Kind == "support" {
		ids = append(ids, *c.SupportID)
	} else {
		ids = append(ids, *c.Left, *c.Right)
	}
	rows, err := tx.Query(ctx, `SELECT id::text,is_blocked FROM users WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var user string
		var blocked bool
		if err = rows.Scan(&user, &blocked); err != nil {
			rows.Close()
			return c, err
		}
		if blocked {
			c.Blocked = true
		}
		if c.Kind == "dating" && user == p.ID && blocked {
			rows.Close()
			return c, domain.ErrForbidden
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return c, err
	}
	if c.MatchID != nil {
		if err := tx.QueryRow(ctx, `SELECT status FROM matches WHERE id=$1::uuid FOR UPDATE`, *c.MatchID).Scan(&c.Status); err != nil {
			return c, err
		}
	}
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM conversations WHERE id=$1::uuid FOR UPDATE`, id).Scan(&status); err != nil {
		return c, err
	}
	if write && c.Kind == "dating" && (status != "active" || c.Status != "active" || c.Blocked) {
		return c, domain.ErrForbidden
	}
	return c, nil
}

const messageJSON = `jsonb_build_object('id',msg.id,'conversation_id',msg.conversation_id,'sequence',msg.sequence,'sender_type',CASE WHEN msg.sender_user_id IS NULL THEN 'admin' ELSE 'user' END,'sender_id',COALESCE(msg.sender_user_id,msg.sender_admin_id),'text',msg.text,'reply_to_id',msg.reply_to_id,'client_message_id',msg.client_message_id,'created_at',msg.created_at)`
const conversationProjection = `SELECT jsonb_build_object('id',c.id,'kind',c.kind,'status',c.status,'match_id',c.match_id,
 'title',CASE WHEN c.kind='support' THEN 'Поддержка' ELSE COALESCE(p.name,'') END,
 'peer',CASE WHEN peer.id IS NULL THEN NULL ELSE jsonb_build_object('id',peer.id,'name',COALESCE(p.name,'')) END,
 'last_message',lm.data,'unread_count',(SELECT count(*) FROM messages um WHERE um.conversation_id=c.id
  AND um.sequence>COALESCE(cr.sequence,0) AND NOT (COALESCE(um.sender_user_id,um.sender_admin_id)=$1::uuid AND CASE WHEN um.sender_admin_id IS NULL THEN 'user' ELSE 'admin' END=$2)),
 'created_at',c.created_at,'last_activity',c.last_activity,'closed_at',c.closed_at)
 FROM conversations c LEFT JOIN matches m ON m.id=c.match_id
 LEFT JOIN users me ON me.id=$1::uuid
 LEFT JOIN users peer ON peer.id=CASE WHEN c.kind='support' AND $2='admin' THEN c.support_user_id WHEN m.person1_id=$1::uuid THEN m.person2_id WHEN m.person2_id=$1::uuid THEN m.person1_id END
 LEFT JOIN profiles p ON p.user_id=peer.id
 LEFT JOIN conversation_reads cr ON cr.conversation_id=c.id AND cr.reader_id=$1::uuid AND cr.reader_kind=$2
 LEFT JOIN LATERAL (SELECT ` + messageJSON + ` AS data FROM messages msg WHERE msg.conversation_id=c.id ORDER BY msg.sequence DESC LIMIT 1) lm ON true
 WHERE (($2='admin' AND c.kind='support' AND EXISTS(SELECT 1 FROM admins WHERE id=$1::uuid AND active)) OR
 ($2='user' AND (c.support_user_id=$1::uuid OR (NOT me.is_blocked AND (m.person1_id=$1::uuid OR m.person2_id=$1::uuid))))) `

func (r *ReleaseRepository) Conversations(ctx context.Context, p domain.Principal, q domain.PageQuery) (domain.PageResult[domain.ConversationView], error) {
	a, b := boundary(q)
	rows, err := r.pool.Query(ctx, conversationProjection+` AND ($3::timestamptz IS NULL OR (c.last_activity,c.id)<($3::timestamptz,$4::uuid)) ORDER BY c.last_activity DESC,c.id DESC LIMIT $5`, p.ID, p.Kind, a, b, q.Limit+1)
	if err != nil {
		return domain.PageResult[domain.ConversationView]{}, releaseError(err)
	}
	defer rows.Close()
	v := []domain.ConversationView{}
	for rows.Next() {
		var data []byte
		var c domain.ConversationView
		if err = rows.Scan(&data); err != nil {
			return domain.PageResult[domain.ConversationView]{}, err
		}
		if err = json.Unmarshal(data, &c); err != nil {
			return domain.PageResult[domain.ConversationView]{}, err
		}
		v = append(v, c)
	}
	return trimPage(v, q), rows.Err()
}
func (r *ReleaseRepository) Conversation(ctx context.Context, p domain.Principal, id string) (domain.ConversationView, error) {
	var data []byte
	var v domain.ConversationView
	err := r.pool.QueryRow(ctx, conversationProjection+` AND c.id=$3::uuid`, p.ID, p.Kind, id).Scan(&data)
	if err != nil {
		return v, releaseError(err)
	}
	err = json.Unmarshal(data, &v)
	return v, err
}
func (r *ReleaseRepository) Support(ctx context.Context, user string) (domain.ConversationView, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ConversationView{}, err
	}
	defer tx.Rollback(ctx)
	var owner string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1::uuid FOR UPDATE`, user).Scan(&owner); err != nil {
		return domain.ConversationView{}, releaseError(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO conversations(kind,support_user_id) VALUES('support',$1::uuid) ON CONFLICT(support_user_id) DO NOTHING`, user); err != nil {
		return domain.ConversationView{}, releaseError(err)
	}
	var id string
	if err = tx.QueryRow(ctx, `SELECT id::text FROM conversations WHERE support_user_id=$1::uuid`, user).Scan(&id); err != nil {
		return domain.ConversationView{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.ConversationView{}, err
	}
	return r.Conversation(ctx, domain.Principal{ID: user, Kind: "user"}, id)
}
func (r *ReleaseRepository) Messages(ctx context.Context, p domain.Principal, id string, q domain.PageQuery, after int64) (domain.PageResult[domain.Message], error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.PageResult[domain.Message]{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = r.authorize(ctx, tx, p, id, false); err != nil {
		return domain.PageResult[domain.Message]{}, err
	}
	var before any
	if q.After != nil {
		var seq int64
		if err = tx.QueryRow(ctx, `SELECT sequence FROM messages WHERE id=$1::uuid AND conversation_id=$2::uuid`, q.After.ID, id).Scan(&seq); err != nil {
			return domain.PageResult[domain.Message]{}, domain.ErrInvalidCursor
		}
		before = seq
	}
	order := "DESC"
	filter := ` AND ($2::bigint IS NULL OR msg.sequence<$2) `
	if after >= 0 {
		order = "ASC"
		before = after
		filter = ` AND msg.sequence>$2 `
	}
	rows, err := tx.Query(ctx, `SELECT `+messageJSON+` FROM messages msg WHERE msg.conversation_id=$1::uuid `+filter+` ORDER BY msg.sequence `+order+` LIMIT $3`, id, before, q.Limit+1)
	if err != nil {
		return domain.PageResult[domain.Message]{}, err
	}
	v := []domain.Message{}
	for rows.Next() {
		var b []byte
		var m domain.Message
		if err = rows.Scan(&b); err != nil {
			rows.Close()
			return domain.PageResult[domain.Message]{}, err
		}
		if err = json.Unmarshal(b, &m); err != nil {
			rows.Close()
			return domain.PageResult[domain.Message]{}, err
		}
		v = append(v, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return domain.PageResult[domain.Message]{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.PageResult[domain.Message]{}, err
	}
	return trimPage(v, q), nil
}
func (r *ReleaseRepository) Send(ctx context.Context, c domain.SendMessage) (domain.Message, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Message{}, err
	}
	defer tx.Rollback(ctx)
	state, err := r.authorize(ctx, tx, c.Principal, c.ConversationID, false)
	if err != nil {
		return domain.Message{}, err
	}
	var prior []byte
	err = tx.QueryRow(ctx, `SELECT `+messageJSON+` FROM messages msg WHERE msg.conversation_id=$1::uuid AND COALESCE(msg.sender_user_id,msg.sender_admin_id)=$2::uuid AND (msg.sender_admin_id IS NOT NULL)=($3='admin') AND msg.client_message_id=$4::uuid`, c.ConversationID, c.Principal.ID, c.Principal.Kind, c.ClientMessageID).Scan(&prior)
	if err == nil {
		var m domain.Message
		if err = json.Unmarshal(prior, &m); err != nil {
			return m, err
		}
		sameReply := m.ReplyToID == nil && c.ReplyToID == nil || m.ReplyToID != nil && c.ReplyToID != nil && *m.ReplyToID == *c.ReplyToID
		if m.Text != c.Text || !sameReply {
			return m, domain.ErrConflict
		}
		return m, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Message{}, err
	}
	// Apply policy only after checking an existing client ID: exact retries return
	// the original message; changed payloads conflict, even if now prohibited.
	if r.policy == nil {
		return domain.Message{}, errors.New("text policy unavailable")
	}
	if err := r.policy.Check(c.Text); err != nil {
		return domain.Message{}, err
	}
	if state.Kind == "dating" && (state.Status != "active" || state.Blocked) {
		return domain.Message{}, domain.ErrForbidden
	}
	var user, admin any
	if c.Principal.Kind == "admin" {
		admin = c.Principal.ID
	} else {
		user = c.Principal.ID
	}
	var msg domain.Message
	var data []byte
	err = tx.QueryRow(ctx, `WITH seq AS (UPDATE conversations SET next_sequence=next_sequence+1,last_activity=clock_timestamp() WHERE id=$1::uuid AND status='active' RETURNING next_sequence), msg AS (
 INSERT INTO messages(conversation_id,sequence,sender_user_id,sender_admin_id,text,reply_to_id,client_message_id,created_at) SELECT $1::uuid,next_sequence,$2::uuid,$3::uuid,$4,$5::uuid,$6::uuid,clock_timestamp() FROM seq RETURNING *) SELECT `+messageJSON+` FROM msg`, c.ConversationID, user, admin, c.Text, c.ReplyToID, c.ClientMessageID).Scan(&data)
	if err != nil {
		return msg, releaseError(err)
	}
	if err = json.Unmarshal(data, &msg); err != nil {
		return msg, err
	}
	kind := "message.created"
	recipients := []string{}
	if state.Kind == "support" {
		kind = "support.message"
		if c.Principal.Kind == "admin" {
			recipients = append(recipients, *state.SupportID)
		} else {
			if err = emitEvent(ctx, tx, nil, true, kind, msg.ID, &c.ConversationID, &msg.Sequence); err != nil {
				return msg, err
			}
		}
	} else {
		peer := *state.Left
		if peer == c.Principal.ID {
			peer = *state.Right
		}
		recipients = append(recipients, peer)
	}
	for _, to := range recipients {
		if err = emitNotification(ctx, tx, to, kind, msg.ID, "Новое сообщение", "Откройте Pulse, чтобы прочитать сообщение", &c.ConversationID, &msg.Sequence); err != nil {
			return msg, err
		}
	}
	// Sender receives a stable event too, so other tabs can catch up.
	if c.Principal.Kind == "user" {
		u := c.Principal.ID
		if err = emitEvent(ctx, tx, &u, false, kind, msg.ID, &c.ConversationID, &msg.Sequence); err != nil {
			return msg, err
		}
	} else {
		if err = emitEvent(ctx, tx, nil, true, kind, msg.ID, &c.ConversationID, &msg.Sequence); err != nil {
			return msg, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return msg, err
	}
	return msg, nil
}
func (r *ReleaseRepository) Read(ctx context.Context, p domain.Principal, id, message string) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	state, err := r.authorize(ctx, tx, p, id, false)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = tx.QueryRow(ctx, `SELECT sequence FROM messages WHERE conversation_id=$1::uuid AND id=$2::uuid`, id, message).Scan(&seq)
	if err != nil {
		return 0, releaseError(err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO conversation_reads(conversation_id,reader_id,reader_kind,sequence) VALUES($1::uuid,$2::uuid,$3,$4) ON CONFLICT(conversation_id,reader_kind,reader_id) DO UPDATE SET sequence=GREATEST(conversation_reads.sequence,EXCLUDED.sequence),updated_at=clock_timestamp() RETURNING sequence`, id, p.ID, p.Kind, seq).Scan(&seq)
	if err != nil {
		return 0, err
	}
	recipients := []string{}
	adminAudience := false
	if state.Kind == "dating" {
		recipients = append(recipients, *state.Left, *state.Right)
	} else {
		recipients = append(recipients, *state.SupportID)
		adminAudience = true
	}
	for _, recipient := range recipients {
		if _, err = tx.Exec(ctx, `INSERT INTO outbox(user_id,type,resource_id,conversation_id,sequence,actor_id,actor_kind) VALUES($1::uuid,'conversation.read',$2::uuid,$2::uuid,$3,$4::uuid,$5)`, recipient, id, seq, p.ID, p.Kind); err != nil {
			return 0, err
		}
	}
	if adminAudience {
		if _, err = tx.Exec(ctx, `INSERT INTO outbox(admin_audience,type,resource_id,conversation_id,sequence,actor_id,actor_kind) VALUES(true,'conversation.read',$1::uuid,$1::uuid,$2,$3::uuid,$4)`, id, seq, p.ID, p.Kind); err != nil {
			return 0, err
		}
	}
	return seq, tx.Commit(ctx)
}

func (r *ReleaseRepository) Close(ctx context.Context, user, match string) error {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT c.id::text FROM conversations c JOIN matches m ON m.id=c.match_id WHERE m.id=$1::uuid AND (m.person1_id=$2::uuid OR m.person2_id=$2::uuid)`, match, user).Scan(&id)
	if err != nil {
		return releaseError(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	c, err := r.authorize(ctx, tx, domain.Principal{ID: user, Kind: "user"}, id, false)
	if err != nil {
		return err
	}
	if c.Status == "closed" {
		return nil
	}
	if _, err = tx.Exec(ctx, `UPDATE matches SET status='closed',closed_at=clock_timestamp() WHERE id=$1::uuid AND status='active'`, match); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE conversations SET status='closed',closed_at=clock_timestamp(),last_activity=clock_timestamp() WHERE id=$1::uuid AND status='active'`, id); err != nil {
		return err
	}
	for _, user := range []string{*c.Left, *c.Right} {
		if err = emitEvent(ctx, tx, &user, false, "match.closed", match, &id, nil); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

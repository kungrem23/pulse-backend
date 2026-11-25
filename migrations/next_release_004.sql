BEGIN;
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM schema_migrations WHERE version='profile_age_003') THEN
  RAISE EXCEPTION 'profile_age_003 is required';
 END IF;
END $$;
ALTER TABLE profiles ADD COLUMN text_status text NOT NULL DEFAULT 'pending' CHECK(text_status IN ('pending','approved','rejected')),
 ADD COLUMN text_policy_version text NOT NULL DEFAULT '', ADD COLUMN admin_hidden boolean NOT NULL DEFAULT false;
CREATE TABLE admins (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), username text NOT NULL UNIQUE CHECK(char_length(btrim(username)) BETWEEN 1 AND 100),
 password_hash text NOT NULL, active boolean NOT NULL DEFAULT true, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE admin_refresh_sessions (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), user_id uuid NOT NULL REFERENCES admins(id), token_hash text NOT NULL UNIQUE,
 expires_at timestamptz NOT NULL, revoked_at timestamptz, replaced_by uuid REFERENCES admin_refresh_sessions(id)
);
ALTER TABLE refresh_sessions ADD COLUMN session_key text NOT NULL DEFAULT '';
ALTER TABLE admin_refresh_sessions ADD COLUMN session_key text NOT NULL DEFAULT '';
CREATE INDEX refresh_session_key_idx ON refresh_sessions(user_id,session_key);
CREATE INDEX admin_refresh_session_key_idx ON admin_refresh_sessions(user_id,session_key);
CREATE TABLE conversations (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), kind text NOT NULL CHECK(kind IN ('dating','support')),
 match_id uuid UNIQUE REFERENCES matches(id), support_user_id uuid UNIQUE REFERENCES users(id),
 status text NOT NULL DEFAULT 'active' CHECK(status IN ('active','closed')),
 created_at timestamptz NOT NULL DEFAULT now(), closed_at timestamptz, last_activity timestamptz NOT NULL DEFAULT now(),
 next_sequence bigint NOT NULL DEFAULT 0 CHECK(next_sequence>=0),
 CHECK ((kind='dating' AND match_id IS NOT NULL AND support_user_id IS NULL) OR (kind='support' AND match_id IS NULL AND support_user_id IS NOT NULL)),
 CHECK((status='active' AND closed_at IS NULL) OR (status='closed' AND closed_at IS NOT NULL)),
 CHECK(kind<>'support' OR status='active')
);
CREATE INDEX conversations_activity_idx ON conversations(last_activity DESC,id DESC);
CREATE TABLE messages (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), conversation_id uuid NOT NULL REFERENCES conversations(id), sequence bigint NOT NULL CHECK(sequence>0),
 sender_user_id uuid REFERENCES users(id), sender_admin_id uuid REFERENCES admins(id),
 text text NOT NULL CHECK(char_length(text) BETWEEN 1 AND 2000), reply_to_id uuid, client_message_id uuid NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK((sender_user_id IS NOT NULL)::int + (sender_admin_id IS NOT NULL)::int = 1),
 UNIQUE(conversation_id,id), UNIQUE(conversation_id,sequence),
 FOREIGN KEY(conversation_id,reply_to_id) REFERENCES messages(conversation_id,id)
);
CREATE UNIQUE INDEX messages_user_idempotency ON messages(conversation_id,sender_user_id,client_message_id) WHERE sender_user_id IS NOT NULL;
CREATE UNIQUE INDEX messages_admin_idempotency ON messages(conversation_id,sender_admin_id,client_message_id) WHERE sender_admin_id IS NOT NULL;
CREATE INDEX messages_history_idx ON messages(conversation_id,sequence DESC);
CREATE TABLE conversation_reads (
 conversation_id uuid NOT NULL REFERENCES conversations(id), reader_id uuid NOT NULL, reader_kind text NOT NULL CHECK(reader_kind IN ('user','admin')),
 sequence bigint NOT NULL CHECK(sequence>=0), updated_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(conversation_id,reader_kind,reader_id)
);
CREATE TABLE reports (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), from_user_id uuid NOT NULL REFERENCES users(id), to_user_id uuid NOT NULL REFERENCES users(id),
 reason text NOT NULL CHECK(reason IN ('spam','harassment','inappropriate_content','fake_profile','underage','other')),
 comment text NOT NULL DEFAULT '' CHECK(char_length(comment)<=1000), status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','processed','rejected')),
 resolution text CHECK(resolution IN ('no_action','user_warned','user_blocked','content_removed')),
 moderator_comment text NOT NULL DEFAULT '' CHECK(char_length(moderator_comment)<=1000), processed_by uuid REFERENCES admins(id), processed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(), CHECK(from_user_id<>to_user_id),
 CHECK((status='pending' AND resolution IS NULL AND processed_by IS NULL AND processed_at IS NULL) OR (status<>'pending' AND resolution IS NOT NULL AND processed_by IS NOT NULL AND processed_at IS NOT NULL)),
 CHECK(status<>'rejected' OR resolution='no_action')
);
CREATE UNIQUE INDEX reports_pending_pair ON reports(from_user_id,to_user_id) WHERE status='pending';
CREATE INDEX reports_page_idx ON reports(status,created_at DESC,id DESC);
CREATE TABLE admin_audit (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), admin_id uuid NOT NULL REFERENCES admins(id), user_id uuid NOT NULL REFERENCES users(id),
 action text NOT NULL CHECK(action IN ('block','unblock','hide','unhide','no_action','user_warned')),
 reason text NOT NULL CHECK(char_length(btrim(reason)) BETWEEN 1 AND 1000), report_id uuid REFERENCES reports(id), created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX admin_audit_user_idx ON admin_audit(user_id,created_at DESC,id DESC);
CREATE TABLE notifications (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), user_id uuid NOT NULL REFERENCES users(id), type text NOT NULL CHECK(type IN ('match.created','message.created','support.message','admin.notification')),
 resource_id uuid NOT NULL, title text NOT NULL, body text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), read_at timestamptz
);
CREATE INDEX notifications_user_page_idx ON notifications(user_id,created_at DESC,id DESC);
CREATE TABLE push_subscriptions (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), user_id uuid NOT NULL REFERENCES users(id), endpoint text NOT NULL UNIQUE,
 session_key text NOT NULL, p256dh text NOT NULL, auth text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), revoked_at timestamptz
);
CREATE TABLE outbox (
 event_id uuid PRIMARY KEY DEFAULT gen_random_uuid(), user_id uuid REFERENCES users(id), admin_audience boolean NOT NULL DEFAULT false,
 actor_id uuid, actor_kind text CHECK(actor_kind IN ('user','admin')),
 type text NOT NULL, resource_id uuid NOT NULL, conversation_id uuid REFERENCES conversations(id), sequence bigint,
 created_at timestamptz NOT NULL DEFAULT now(), attempts int NOT NULL DEFAULT 0, available_at timestamptz NOT NULL DEFAULT now(),
 lease_until timestamptz, lease_token uuid, completed_at timestamptz, realtime_at timestamptz,
 CHECK((user_id IS NOT NULL AND NOT admin_audience) OR (user_id IS NULL AND admin_audience))
);
CREATE INDEX outbox_pending_idx ON outbox(available_at,created_at) WHERE completed_at IS NULL;
CREATE TABLE push_deliveries (
 event_id uuid NOT NULL REFERENCES outbox(event_id), subscription_id uuid NOT NULL REFERENCES push_subscriptions(id),
 completed_at timestamptz, PRIMARY KEY(event_id,subscription_id)
);
-- Backfill is data preserving, emits no notifications, and can be rerun independently.
INSERT INTO conversations(kind,match_id,status,created_at,last_activity,closed_at)
 SELECT 'dating',id,status,created_at,COALESCE(closed_at,created_at),closed_at FROM matches
 ON CONFLICT(match_id) DO NOTHING;
INSERT INTO schema_migrations(version) VALUES('next_release_004');
COMMIT;

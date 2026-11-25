package pgtest

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestNextReleaseMigrationPreservesUUIDData(t *testing.T) {
	p := newDatabase(t, migrations[:3])
	ctx := context.Background()
	_, e := p.Exec(ctx, `INSERT INTO users(id,email,password_hash,age) VALUES('11111111-1111-4111-8111-111111111111','old-a@test.test','hash',25),('22222222-2222-4222-8222-222222222222','old-b@test.test','hash',26),('33333333-3333-4333-8333-333333333333','old-c@test.test','hash',27);
 INSERT INTO profiles(user_id,name,sex,city,bio) SELECT id,'Анна','female','Москва','Сохранить текст' FROM users;
 INSERT INTO matches(person1_id,person2_id) VALUES('11111111-1111-4111-8111-111111111111','22222222-2222-4222-8222-222222222222');
 INSERT INTO matches(person1_id,person2_id,status,closed_at) VALUES('11111111-1111-4111-8111-111111111111','33333333-3333-4333-8333-333333333333','closed',now());`)
	if e != nil {
		t.Fatal(e)
	}
	snapshot := func() string {
		var v string
		if e := p.QueryRow(ctx, `SELECT jsonb_build_object('users',(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM users u),'matches',(SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM matches m),'profiles',(SELECT jsonb_agg(jsonb_build_object('id',user_id,'name',name,'city',city,'bio',bio) ORDER BY user_id) FROM profiles))::text`).Scan(&v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	before := snapshot()
	data, e := os.ReadFile(filepath.Join(migrationsDir(t), "next_release_004.sql"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, string(data)); e != nil {
		t.Fatal(e)
	}
	if snapshot() != before {
		t.Fatal("migration changed source data")
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM conversations c JOIN matches m ON m.id=c.match_id WHERE c.status=m.status AND c.created_at=m.created_at AND c.closed_at IS NOT DISTINCT FROM m.closed_at`).Scan(&count); e != nil || count != 2 {
		t.Fatal("incorrect backfill", count, e)
	}
	for range 2 {
		if _, e = p.Exec(ctx, `INSERT INTO conversations(kind,match_id,status,created_at,last_activity,closed_at) SELECT 'dating',id,status,created_at,COALESCE(closed_at,created_at),closed_at FROM matches ON CONFLICT(match_id) DO NOTHING`); e != nil {
			t.Fatal(e)
		}
	}
	p.QueryRow(ctx, `SELECT count(*) FROM conversations`).Scan(&count)
	if count != 2 {
		t.Fatal("duplicate backfill")
	}
	p.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&count)
	if count != 0 {
		t.Fatal("backfill emitted events")
	}
}

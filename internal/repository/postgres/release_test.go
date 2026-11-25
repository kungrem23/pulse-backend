package postgres_test

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/kungrem23/pulse-backend/internal/app/matching/matchtest"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/repository/postgres"
	"github.com/kungrem23/pulse-backend/internal/testsupport/pgtest"
	"github.com/kungrem23/pulse-backend/internal/textpolicy"
	"sync"
	"testing"
)

func releasePair(t *testing.T, f matchingFixture) (string, string, string, string) {
	t.Helper()
	create := func() string { return f.createUser(t, structSpec(), false, 18, 120, domain.SearchSexAny) }
	a, b := create(), create()
	repo := postgres.NewSwipeRepository(f.pool)
	if _, e := repo.Save(context.Background(), a, b, true); e != nil {
		t.Fatal(e)
	}
	m, e := repo.Save(context.Background(), b, a, true)
	if e != nil {
		t.Fatal(e)
	}
	return a, b, m.ID, *m.ConversationID
}

func structSpec() matchtest.UserSpec {
	return matchtest.UserSpec{Name: "Анна", Age: 25, Sex: domain.SexFemale, City: "Москва", PhotoPositions: []int16{1}}
}
func TestReleaseTransactionsAndLocks(t *testing.T) {
	ctx := context.Background()
	f := matchingFixture{pgtest.NewDatabase(t)}
	r := postgres.NewReleaseRepository(f.pool, textpolicy.Default())
	a, b, match, conv := releasePair(t, f)
	p := domain.Principal{ID: a, Kind: "user"}
	// Concurrent retries use one sequence, one message and one recipient notification.
	id := uuid.NewString()
	cmd := domain.SendMessage{Principal: p, ConversationID: conv, Text: "Привет", ClientMessageID: id}
	var wg sync.WaitGroup
	results := make(chan domain.Message, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, e := r.Send(ctx, cmd)
			if e != nil {
				t.Error(e)
			}
			results <- m
		}()
	}
	wg.Wait()
	close(results)
	seen := map[string]bool{}
	for m := range results {
		seen[m.ID] = true
		if m.Sequence != 1 {
			t.Error("duplicate sequence")
		}
	}
	if len(seen) != 1 {
		t.Fatal("duplicate message")
	}
	var first string
	for id := range seen {
		first = id
	}
	var unread int
	v, e := r.Conversation(ctx, domain.Principal{ID: b, Kind: "user"}, conv)
	if e != nil || v.UnreadCount != 1 {
		t.Fatal("unread", v, e)
	}
	v, e = r.Conversation(ctx, p, conv)
	if e != nil || v.UnreadCount != 0 {
		t.Fatal("own unread", v, e)
	}
	if _, e = r.Read(ctx, domain.Principal{ID: b, Kind: "user"}, conv, first); e != nil {
		t.Fatal(e)
	}
	v, e = r.Conversation(ctx, domain.Principal{ID: b, Kind: "user"}, conv)
	unread = v.UnreadCount
	if e != nil || unread != 0 {
		t.Fatal("read did not advance", v, e)
	}
	// Sleep never prevents existing communication.
	if _, e = f.pool.Exec(ctx, `UPDATE profiles SET is_sleeping=true WHERE user_id=$1`, a); e != nil {
		t.Fatal(e)
	}
	cmd.ClientMessageID = uuid.NewString()
	if _, e = r.Send(ctx, cmd); e != nil {
		t.Fatal("sleep blocked chat", e)
	}
	other, _, _, otherConv := releasePair(t, f)
	foreign, e := r.Send(ctx, domain.SendMessage{Principal: domain.Principal{ID: other, Kind: "user"}, ConversationID: otherConv, Text: "Другой диалог", ClientMessageID: uuid.NewString()})
	if e != nil {
		t.Fatal(e)
	}
	cmd.ReplyToID = &foreign.ID
	cmd.ClientMessageID = uuid.NewString()
	if _, e = r.Send(ctx, cmd); !errors.Is(e, domain.ErrNotFound) {
		t.Fatal("foreign reply accepted", e)
	}
	cmd.ReplyToID = nil
	// An outbox error rolls back the message and sequence allocation.
	if _, e = f.pool.Exec(ctx, `CREATE FUNCTION reject_outbox() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'test rollback';END$$;CREATE TRIGGER reject_outbox BEFORE INSERT ON outbox FOR EACH ROW EXECUTE FUNCTION reject_outbox()`); e != nil {
		t.Fatal(e)
	}
	var before, after int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE conversation_id=$1`, conv).Scan(&before)
	cmd.ClientMessageID = uuid.NewString()
	if _, e = r.Send(ctx, cmd); e == nil {
		t.Fatal("outbox failure ignored")
	}
	f.pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE conversation_id=$1`, conv).Scan(&after)
	if before != after {
		t.Fatal("rollback lost atomicity")
	}
	f.pool.Exec(ctx, `DROP TRIGGER reject_outbox ON outbox;DROP FUNCTION reject_outbox()`)
	// Send and Close share locks; after Close returns all later sends fail.
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		cmd.ClientMessageID = uuid.NewString()
		_, e := r.Send(ctx, cmd)
		if e != nil && !errors.Is(e, domain.ErrForbidden) {
			t.Error(e)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		if e := r.Close(ctx, a, match); e != nil {
			t.Error(e)
		}
	}()
	close(start)
	wg.Wait()
	cmd.ClientMessageID = uuid.NewString()
	if _, e = r.Send(ctx, cmd); !errors.Is(e, domain.ErrForbidden) {
		t.Fatal("send after close", e)
	}
	if _, e = r.Messages(ctx, p, conv, domain.PageQuery{Limit: 10}, 0); e != nil {
		t.Fatal("closed history", e)
	}
	// Concurrent create-or-get support returns the same permanent conversation.
	supports := make(chan string, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, e := r.Support(ctx, a)
			if e != nil {
				t.Error(e)
			}
			supports <- c.ID
		}()
	}
	wg.Wait()
	close(supports)
	one := map[string]bool{}
	for id := range supports {
		one[id] = true
	}
	if len(one) != 1 {
		t.Fatal("support race", one)
	}
}
func TestProfileScanResumesAndPreservesHidden(t *testing.T) {
	ctx := context.Background()
	f := matchingFixture{pgtest.NewDatabase(t)}
	a, _, _, _ := releasePair(t, f)
	r := postgres.NewReleaseRepository(f.pool, textpolicy.Default())
	_, e := f.pool.Exec(ctx, `UPDATE profiles SET text_status='pending',text_policy_version='',admin_hidden=true,bio='БЛЯДЬ' WHERE user_id=$1`, a)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.ScanProfiles(ctx); e != nil {
		t.Fatal(e)
	}
	if n, e := r.ScanProfiles(ctx); e != nil || n != 0 {
		t.Fatal("scan not resumable", n, e)
	}
	var status, bio string
	var hidden bool
	f.pool.QueryRow(ctx, `SELECT text_status,admin_hidden,bio FROM profiles WHERE user_id=$1`, a).Scan(&status, &hidden, &bio)
	if status != "rejected" || !hidden || bio != "БЛЯДЬ" {
		t.Fatal("scan destroyed data or hid state")
	}
}
func TestSendVersusBlockAndUnblock(t *testing.T) {
	ctx := context.Background()
	f := matchingFixture{pgtest.NewDatabase(t)}
	admins := postgres.NewAdminRepository(f.pool)
	if e := admins.Bootstrap(ctx, "operator", "test-hash"); e != nil {
		t.Fatal(e)
	}
	admin, e := admins.ByUsername(ctx, "operator")
	if e != nil {
		t.Fatal(e)
	}
	r := postgres.NewReleaseRepository(f.pool, textpolicy.Default())
	for range 10 {
		a, _, match, conv := releasePair(t, f)
		p := domain.Principal{ID: a, Kind: "user"}
		cmd := domain.SendMessage{Principal: p, ConversationID: conv, Text: "Привет", ClientMessageID: uuid.NewString()}
		action := domain.UserAction{Principal: domain.Principal{ID: admin.ID, Kind: "admin"}, UserID: a, Action: "block", Reason: "Проверка гонки"}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, e := r.Send(ctx, cmd)
			if e != nil && !errors.Is(e, domain.ErrForbidden) {
				t.Error(e)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if e := r.Action(ctx, action); e != nil {
				t.Error(e)
			}
		}()
		close(start)
		wg.Wait()
		cmd.ClientMessageID = uuid.NewString()
		if _, e := r.Send(ctx, cmd); !errors.Is(e, domain.ErrForbidden) {
			t.Fatal("send after block", e)
		}
		action.Action = "unblock"
		if e = r.Action(ctx, action); e != nil {
			t.Fatal(e)
		}
		if _, e = r.Send(ctx, cmd); e != nil {
			t.Fatal("unblock did not restore active chat", e)
		}
		var status string
		f.pool.QueryRow(ctx, `SELECT status FROM matches WHERE id=$1`, match).Scan(&status)
		if status != "active" {
			t.Fatal("block permanently closed match")
		}
	}
}

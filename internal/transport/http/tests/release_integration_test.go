//go:build integration

package httpapi_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/kungrem23/pulse-backend/internal/app/adminauth"
	"github.com/kungrem23/pulse-backend/internal/app/delivery"
	appdiscovery "github.com/kungrem23/pulse-backend/internal/app/discovery"
	"github.com/kungrem23/pulse-backend/internal/app/identity"
	apprelease "github.com/kungrem23/pulse-backend/internal/app/release"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/push"
	"github.com/kungrem23/pulse-backend/internal/realtime"
	"github.com/kungrem23/pulse-backend/internal/repository/postgres"
	"github.com/kungrem23/pulse-backend/internal/security"
	"github.com/kungrem23/pulse-backend/internal/textpolicy"
	"github.com/kungrem23/pulse-backend/internal/transport/http/httpx/contracttest"
	httprelease "github.com/kungrem23/pulse-backend/internal/transport/http/release"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type releaseFixture struct {
	s                   *integrationServer
	repo                *postgres.ReleaseRepository
	worker              *delivery.Worker
	hub                 *realtime.Hub
	http                *httptest.Server
	pushCalls           atomic.Int32
	pushStatus          atomic.Int32
	endpoint            string
	adminID, adminToken string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	s := newS3IntegrationServer(t)
	f := &releaseFixture{s: s}
	f.pushStatus.Store(201)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.pushCalls.Add(1)
		data, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Content-Encoding") != "aes128gcm" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") || len(data) < 100 {
			t.Error("invalid encrypted Web Push protocol")
		}
		w.WriteHeader(int(f.pushStatus.Load()))
	}))
	t.Cleanup(fake.Close)
	f.endpoint = fake.URL
	priv, pub, e := webpush.GenerateVAPIDKeys()
	if e != nil {
		t.Fatal(e)
	}
	sender, e := push.New(push.Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:test@example.test", TestEndpoint: fake.URL, TestMode: true})
	if e != nil {
		t.Fatal(e)
	}
	policy := textpolicy.Default()
	f.repo = postgres.NewReleaseRepository(s.pool, policy)
	admins := postgres.NewAdminRepository(s.pool)
	us := postgres.NewRefreshSessionRepository(s.pool)
	as := postgres.NewAdminRefreshSessionRepository(s.pool)
	passwords, _ := security.NewPasswordManager(4)
	hash, _ := passwords.Hash("admin-pass123")
	if e = admins.Bootstrap(context.Background(), "operator", hash); e != nil {
		t.Fatal(e)
	}
	a, e := admins.ByUsername(context.Background(), "operator")
	if e != nil {
		t.Fatal(e)
	}
	f.adminID = a.ID
	adminAuth := adminauth.NewPersistent(admins, passwords, s.tokens, as)
	ids := identity.New(s.tokens, postgres.NewUserRepository(s.pool), admins, us, as)
	f.hub = realtime.New(ids, []string{"https://pulse.test"})
	f.hub.Allowed = f.repo.EventAllowed
	t.Cleanup(f.hub.Close)
	s.release = &httprelease.Handler{Service: apprelease.New(f.repo, policy, sender, postgres.NewPhotoRepository(s.pool), s.storage), Identity: ids, Admin: adminAuth, Hub: f.hub}
	s.adminAuth = adminAuth
	s.likes = appdiscovery.NewLikesService(postgres.NewLikesRepository(s.pool), postgres.NewSearchStateRepository(s.pool), s.storage)
	f.worker = &delivery.Worker{Repo: f.repo, Push: sender, Realtime: f.hub}
	f.http = httptest.NewServer(s.router(t))
	t.Cleanup(f.http.Close)
	response := s.do(t, "/api/v1/admin/auth/login", `{"username":"operator","password":"admin-pass123"}`, "")
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	f.adminToken = decodeSession(t, response).AccessToken
	return f
}
func (f *releaseFixture) request(t *testing.T, method, path, body, token string, status int) *httptest.ResponseRecorder {
	t.Helper()
	res := f.s.request(t, method, path, body, token)
	if res.Code != status {
		t.Fatalf("%s %s: want %d got %d: %s", method, path, status, res.Code, res.Body)
	}
	template := path
	switch {
	case strings.Contains(path, "/conversations/"):
		parts := strings.Split(path, "/")
		for i := range parts {
			if i > 0 && parts[i-1] == "conversations" {
				parts[i] = "{conversation_id}"
			}
		}
		template = strings.Join(parts, "/")
	case strings.HasPrefix(path, "/api/v1/admin/users/"):
		parts := strings.Split(path, "/")
		parts[5] = "{user_id}"
		template = strings.Join(parts, "/")
	case strings.HasPrefix(path, "/api/v1/admin/reports/"):
		template = "/api/v1/admin/reports/{report_id}"
	case strings.HasPrefix(path, "/api/v1/matches/"):
		template = "/api/v1/matches/{match_id}"
	case strings.HasPrefix(path, "/api/v1/notifications/"):
		template = "/api/v1/notifications/{notification_id}/read"
	case strings.HasPrefix(path, "/api/v1/push/subscriptions/"):
		template = "/api/v1/push/subscriptions/{subscription_id}"
	}
	template = strings.Split(template, "?")[0]
	contracttest.Load(t).CheckResponse(t, method, template, res)
	return res
}
func (f *releaseFixture) person(t *testing.T, email, sex string) (string, sessionTokens) {
	t.Helper()
	res := f.request(t, "POST", "/api/v1/auth/register", fmt.Sprintf(`{"email":%q,"password":"password123","age":18}`, email), "", 201)
	var reg struct {
		User domain.User `json:"user"`
	}
	json.Unmarshal(res.Body.Bytes(), &reg)
	token := decodeSession(t, res)
	f.request(t, "PUT", "/api/v1/profile", fmt.Sprintf(`{"name":"Анна","age":25,"sex":%q,"city":"Москва"}`, sex), token.AccessToken, 200)
	f.request(t, "PUT", "/api/v1/preferences", `{"min_age":18,"max_age":120,"sex":"any"}`, token.AccessToken, 200)
	resp := httptest.NewRecorder()
	f.s.router(t).ServeHTTP(resp, photoRequest(t, photoPNG(t), 1, token.AccessToken))
	if resp.Code != 201 {
		t.Fatal(resp.Body.String())
	}
	return reg.User.ID, token
}
func messageBody(text, id string, reply *string) string {
	b, _ := json.Marshal(map[string]any{"text": text, "client_message_id": id, "reply_to_id": reply})
	return string(b)
}
func (f *releaseFixture) match(t *testing.T, a, b string, at, bt sessionTokens) (string, string) {
	t.Helper()
	f.request(t, "POST", "/api/v1/swipes", fmt.Sprintf(`{"to_user_id":%q,"is_like":true}`, b), at.AccessToken, 200)
	f.request(t, "GET", "/api/v1/likes?limit=1", "", bt.AccessToken, 200)
	res := f.request(t, "POST", "/api/v1/swipes", fmt.Sprintf(`{"to_user_id":%q,"is_like":true}`, a), bt.AccessToken, 200)
	var v struct{ MatchID, ConversationID string }
	var data map[string]any
	json.Unmarshal(res.Body.Bytes(), &data)
	v.MatchID, _ = data["match_id"].(string)
	v.ConversationID, _ = data["conversation_id"].(string)
	if v.ConversationID == "" {
		t.Fatal("match has no conversation")
	}
	return v.MatchID, v.ConversationID
}
func TestNextReleaseHTTPAndWebSocket(t *testing.T) {
	f := newReleaseFixture(t)
	ctx := context.Background()
	a, at := f.person(t, "a@release.test", "female")
	b, bt := f.person(t, "b@release.test", "male")
	_, ct := f.person(t, "c@release.test", "male")
	// Real subscription data and an actual encrypted protocol request to a local fake push service.
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	subscription := fmt.Sprintf(`{"endpoint":%q,"keys":{"p256dh":%q,"auth":%q}}`, f.endpoint, base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(auth))
	f.request(t, "POST", "/api/v1/push/subscriptions", subscription, bt.AccessToken, 200)
	f.request(t, "POST", "/api/v1/push/subscriptions", subscription, ct.AccessToken, 409)
	match, conv := f.match(t, a, b, at, bt)
	path := "/api/v1/conversations/" + conv + "/messages"
	for _, query := range []string{"?after_sequence=%zz", "?after_sequence=", "?after_sequence=1&after_sequence=2"} {
		f.request(t, "GET", path+query, "", at.AccessToken, 400)
	}
	ticket := f.request(t, "POST", "/api/v1/realtime/tickets", "", bt.AccessToken, 201)
	var tk struct {
		Ticket string `json:"ticket"`
	}
	json.Unmarshal(ticket.Body.Bytes(), &tk)
	headers := http.Header{"Origin": []string{"https://pulse.test"}}
	wsCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	socket, _, e := websocket.Dial(wsCtx, strings.Replace(f.http.URL, "http", "ws", 1)+"/api/v1/realtime?ticket="+tk.Ticket, &websocket.DialOptions{HTTPHeader: headers})
	if e != nil {
		t.Fatal(e)
	}
	defer socket.CloseNow()
	_, resp, e := websocket.Dial(wsCtx, strings.Replace(f.http.URL, "http", "ws", 1)+"/api/v1/realtime?ticket="+tk.Ticket, &websocket.DialOptions{HTTPHeader: headers})
	if e == nil || resp.StatusCode != 401 {
		t.Fatal("ticket reused")
	}
	// Rejection preserves profile and creates no messages or outbox rows.
	var before, after int
	f.s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&before)
	f.request(t, "PUT", "/api/v1/profile", `{"name":"Анна","age":25,"sex":"female","city":"Москва","bio":"БЛЯДЬ"}`, at.AccessToken, 422)
	f.request(t, "POST", path, messageBody("оральный секс", uuid.NewString(), nil), at.AccessToken, 422)
	f.s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&after)
	if before != after {
		t.Fatal("rejection emitted event")
	}
	id := uuid.NewString()
	res := f.request(t, "POST", path, messageBody("Привет", id, nil), at.AccessToken, 201)
	var first domain.Message
	json.Unmarshal(res.Body.Bytes(), &first)
	repeat := f.request(t, "POST", path, messageBody("Привет", id, nil), at.AccessToken, 201)
	var replay domain.Message
	json.Unmarshal(repeat.Body.Bytes(), &replay)
	if first.ID != replay.ID || first.Sequence != 1 {
		t.Fatal("message idempotency failed")
	}
	f.request(t, "POST", path, messageBody("Иное", id, nil), at.AccessToken, 409)
	f.request(t, "POST", path, messageBody("БЛЯДЬ", id, nil), at.AccessToken, 409)
	f.request(t, "GET", path, "", ct.AccessToken, 404)
	f.request(t, "GET", "/api/v1/admin/conversations/"+conv+"/messages", "", f.adminToken, 403)
	replyID := strings.ToUpper(first.ID)
	replyClientID := uuid.NewString()
	res = f.request(t, "POST", path, messageBody("Ответ", replyClientID, &replyID), bt.AccessToken, 201)
	f.request(t, "POST", path, messageBody("Ответ", replyClientID, &replyID), bt.AccessToken, 201)
	var second domain.Message
	json.Unmarshal(res.Body.Bytes(), &second)
	f.request(t, "GET", "/api/v1/conversations", "", bt.AccessToken, 200)
	f.request(t, "PUT", "/api/v1/conversations/"+conv+"/read", fmt.Sprintf(`{"message_id":%q}`, second.ID), bt.AccessToken, 200)
	f.request(t, "PUT", "/api/v1/conversations/"+conv+"/read", fmt.Sprintf(`{"message_id":%q}`, first.ID), bt.AccessToken, 200)
	f.request(t, "GET", path+"?after_sequence=1", "", bt.AccessToken, 200)
	if e = f.worker.Step(ctx); e != nil {
		t.Fatal(e)
	}
	if f.pushCalls.Load() == 0 {
		t.Fatal("push protocol was not exercised")
	}
	_, data, e := socket.Read(wsCtx)
	if e != nil {
		t.Fatal(e)
	}
	var event domain.Event
	if json.Unmarshal(data, &event) != nil || event.ID == "" || event.Version != 1 {
		t.Fatal("bad event frame")
	}
	f.request(t, "DELETE", "/api/v1/matches/"+match, "", at.AccessToken, 204)
	f.request(t, "DELETE", "/api/v1/matches/"+match, "", at.AccessToken, 204)
	f.request(t, "POST", path, messageBody("Закрыто", uuid.NewString(), nil), at.AccessToken, 403)
	f.request(t, "GET", path, "", at.AccessToken, 200)
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/hide", `{"reason":"Проверка"}`, f.adminToken, 204)
	f.request(t, "PUT", "/api/v1/profile", `{"name":"Анна","age":25,"sex":"female","city":"Москва","bio":"Новый текст"}`, at.AccessToken, 200)
	var hidden bool
	f.s.pool.QueryRow(ctx, `SELECT admin_hidden FROM profiles WHERE user_id=$1`, a).Scan(&hidden)
	if !hidden {
		t.Fatal("profile update removed admin hide")
	}
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/block", `{"reason":"Жалоба"}`, f.adminToken, 200)
	f.request(t, "GET", "/api/v1/feed", "", at.AccessToken, 403)
	// Fresh restricted login after block; previously issued refresh is revoked.
	f.request(t, "POST", "/api/v1/auth/refresh", fmt.Sprintf(`{"refresh_token":%q}`, at.RefreshToken), "", 401)
	login := f.request(t, "POST", "/api/v1/auth/login", `{"email":"a@release.test","password":"password123"}`, "", 200)
	at = decodeSession(t, login)
	f.request(t, "GET", "/api/v1/auth/state", "", at.AccessToken, 200)
	f.request(t, "GET", "/api/v1/likes", "", at.AccessToken, 403)
	f.request(t, "GET", path, "", at.AccessToken, 403)
	support := f.request(t, "POST", "/api/v1/support", "", at.AccessToken, 200)
	var sc domain.ConversationView
	json.Unmarshal(support.Body.Bytes(), &sc)
	f.request(t, "POST", "/api/v1/conversations/"+sc.ID+"/messages", messageBody("Прошу пересмотреть решение", uuid.NewString(), nil), at.AccessToken, 201)
	f.request(t, "POST", "/api/v1/admin/conversations/"+sc.ID+"/messages", messageBody("Рассмотрим обращение", uuid.NewString(), nil), f.adminToken, 201)
	f.request(t, "GET", "/api/v1/admin/support", "", f.adminToken, 200)
	f.request(t, "GET", "/api/v1/admin/users/"+a, "", f.adminToken, 200)
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/unblock", `{"reason":"Апелляция принята"}`, f.adminToken, 204)
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/unhide", `{"reason":"Текст допустим"}`, f.adminToken, 204)
	f.request(t, "POST", path, messageBody("Всё ещё закрыто", uuid.NewString(), nil), at.AccessToken, 403)
	f.request(t, "GET", "/api/v1/notifications", "", at.AccessToken, 200)
	// Two moderators cannot both process one report; the sanction is real.
	report := f.request(t, "POST", "/api/v1/reports", fmt.Sprintf(`{"to_user_id":%q,"reason":"spam","comment":"Цитата: блядь"}`, b), at.AccessToken, 201)
	var rp domain.Report
	json.Unmarshal(report.Body.Bytes(), &rp)
	f.request(t, "POST", "/api/v1/reports", fmt.Sprintf(`{"to_user_id":%q,"reason":"spam"}`, b), at.AccessToken, 409)
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := f.s.patch(t, "/api/v1/admin/reports/"+rp.ID, `{"status":"processed","resolution":"user_blocked","comment":"Подтверждено"}`, f.adminToken)
			statuses <- rr.Code
		}()
	}
	wg.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("report race: %v", counts)
	}
	var blocked bool
	f.s.pool.QueryRow(ctx, `SELECT is_blocked FROM users WHERE id=$1`, b).Scan(&blocked)
	if !blocked {
		t.Fatal("report did not block user")
	}
}
func TestOutboxRetriesLeaseAndExpiredSubscription(t *testing.T) {
	f := newReleaseFixture(t)
	ctx := context.Background()
	a, at := f.person(t, "retry-a@release.test", "female")
	b, bt := f.person(t, "retry-b@release.test", "male")
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	body := fmt.Sprintf(`{"endpoint":%q,"keys":{"p256dh":%q,"auth":%q}}`, f.endpoint, base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(auth))
	res := f.request(t, "POST", "/api/v1/push/subscriptions", body, bt.AccessToken, 200)
	var sub domain.Subscription
	json.Unmarshal(res.Body.Bytes(), &sub)
	f.match(t, a, b, at, bt)
	f.pushStatus.Store(500)
	if e := f.worker.Step(ctx); e != nil {
		t.Fatal(e)
	}
	var pending int
	if e := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE completed_at IS NULL`).Scan(&pending); e != nil || pending != 1 {
		t.Fatal("failed push not retained", pending, e)
	}
	var attempts int
	f.s.pool.QueryRow(ctx, `SELECT attempts FROM outbox WHERE completed_at IS NULL`).Scan(&attempts)
	if attempts != 1 {
		t.Fatal("retry attempt", attempts)
	}
	// Claim then simulate a crash: a new worker recovers only after the lease expires.
	f.s.pool.Exec(ctx, `UPDATE outbox SET available_at=clock_timestamp() WHERE completed_at IS NULL`)
	events, e := f.repo.Claim(ctx)
	if e != nil || len(events) != 1 {
		t.Fatal("claim", events, e)
	}
	again, e := f.repo.Claim(ctx)
	if e != nil || len(again) != 0 {
		t.Fatal("lease was not exclusive")
	}
	f.s.pool.Exec(ctx, `UPDATE outbox SET lease_until=clock_timestamp()-interval '1 second' WHERE completed_at IS NULL`)
	recovered, e := f.repo.Claim(ctx)
	if e != nil || len(recovered) != 1 || recovered[0].ID != events[0].ID || recovered[0].LeaseToken == events[0].LeaseToken {
		t.Fatal("crash recovery", recovered, e)
	}
	if e = f.repo.FinishEvent(ctx, events[0], true); e != nil {
		t.Fatal(e)
	}
	f.s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE completed_at IS NULL`).Scan(&pending)
	if pending != 1 {
		t.Fatal("stale worker completed reclaimed event")
	}
	if e = f.repo.FinishEvent(ctx, recovered[0], false); e != nil {
		t.Fatal(e)
	}
	f.s.pool.Exec(ctx, `UPDATE outbox SET available_at=clock_timestamp() WHERE completed_at IS NULL`)
	f.pushStatus.Store(410)
	if e = f.worker.Step(ctx); e != nil {
		t.Fatal(e)
	}
	var revoked bool
	f.s.pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM push_subscriptions WHERE id=$1`, sub.ID).Scan(&revoked)
	if !revoked {
		t.Fatal("expired subscription not revoked")
	}
	f.s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE completed_at IS NULL`).Scan(&pending)
	if pending != 0 {
		t.Fatal("expired push event unfinished")
	}
	exhausted := uuid.NewString()
	if _, e = f.s.pool.Exec(ctx, `INSERT INTO outbox(event_id,user_id,type,resource_id,attempts,lease_until,lease_token) VALUES($1::uuid,$2::uuid,'support.message',$2::uuid,12,clock_timestamp()-interval '1 second',gen_random_uuid())`, exhausted, a); e != nil {
		t.Fatal(e)
	}
	claimed, e := f.repo.Claim(ctx)
	if e != nil || len(claimed) != 0 {
		t.Fatal("exhausted lease was retried", claimed, e)
	}
	var completed bool
	f.s.pool.QueryRow(ctx, `SELECT completed_at IS NOT NULL FROM outbox WHERE event_id=$1`, exhausted).Scan(&completed)
	if !completed {
		t.Fatal("exhausted lease was not finalized")
	}

}
func TestSessionsLikesPaginationAndInbox(t *testing.T) {
	f := newReleaseFixture(t)
	ctx := context.Background()
	a, at := f.person(t, "lists-a@release.test", "female")
	b, bt := f.person(t, "lists-b@release.test", "male")
	c, ct := f.person(t, "lists-c@release.test", "male")
	for _, token := range []sessionTokens{bt, ct} {
		f.request(t, "POST", "/api/v1/swipes", fmt.Sprintf(`{"to_user_id":%q,"is_like":true}`, a), token.AccessToken, 200)
	}
	res := f.request(t, "GET", "/api/v1/likes?limit=1", "", at.AccessToken, 200)
	var first struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next_cursor"`
	}
	json.Unmarshal(res.Body.Bytes(), &first)
	if len(first.Items) != 1 || first.Next == "" {
		t.Fatal("likes keyset page")
	}
	res = f.request(t, "GET", "/api/v1/likes?limit=1&cursor="+first.Next, "", at.AccessToken, 200)
	var last struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next_cursor"`
	}
	json.Unmarshal(res.Body.Bytes(), &last)
	if len(last.Items) != 1 || last.Next != "" || bytesEqual(first.Items[0], last.Items[0]) {
		t.Fatal("likes keyset continuation")
	}
	f.request(t, "GET", "/api/v1/likes?cursor="+first.Next, "", bt.AccessToken, 400)
	f.request(t, "POST", "/api/v1/admin/users/"+c+"/hide", `{"reason":"Скрыть из лайков"}`, f.adminToken, 204)
	res = f.request(t, "GET", "/api/v1/likes", "", at.AccessToken, 200)
	var likes struct {
		Items []struct {
			UserID string `json:"user_id"`
		} `json:"items"`
	}
	json.Unmarshal(res.Body.Bytes(), &likes)
	if len(likes.Items) != 1 || likes.Items[0].UserID != b {
		t.Fatal("hidden incoming like visible")
	}
	f.request(t, "POST", "/api/v1/swipes", fmt.Sprintf(`{"to_user_id":%q,"is_like":true}`, c), at.AccessToken, 404)
	f.request(t, "POST", "/api/v1/admin/users/"+a+"/notifications", `{"title":"Информация","message":"Ответ администрации"}`, f.adminToken, 202)
	res = f.request(t, "GET", "/api/v1/notifications?limit=1", "", at.AccessToken, 200)
	var inbox struct {
		Items []domain.Notification `json:"items"`
	}
	json.Unmarshal(res.Body.Bytes(), &inbox)
	if len(inbox.Items) != 1 {
		t.Fatal("missing notification")
	}
	f.request(t, "PUT", "/api/v1/notifications/"+inbox.Items[0].ID+"/read", "", bt.AccessToken, 404)
	f.request(t, "PUT", "/api/v1/notifications/"+inbox.Items[0].ID+"/read", "", at.AccessToken, 200)
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	body := fmt.Sprintf(`{"endpoint":%q,"keys":{"p256dh":%q,"auth":%q}}`, f.endpoint, base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(auth))
	f.request(t, "POST", "/api/v1/push/subscriptions", body, at.AccessToken, 200)
	login := f.request(t, "POST", "/api/v1/auth/login", `{"email":"lists-a@release.test","password":"password123"}`, "", 200)
	other := decodeSession(t, login)
	res = f.request(t, "POST", "/api/v1/push/subscriptions", body, other.AccessToken, 200)
	var sub domain.Subscription
	json.Unmarshal(res.Body.Bytes(), &sub)
	rotated := f.request(t, "POST", "/api/v1/auth/refresh", fmt.Sprintf(`{"refresh_token":%q}`, other.RefreshToken), "", 200)
	next := decodeSession(t, rotated)
	f.request(t, "GET", "/api/v1/auth/state", "", other.AccessToken, 200)
	f.request(t, "POST", "/api/v1/auth/logout", fmt.Sprintf(`{"refresh_token":%q}`, at.RefreshToken), at.AccessToken, 204)
	var revoked bool
	f.s.pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM push_subscriptions WHERE id=$1`, sub.ID).Scan(&revoked)
	if revoked {
		t.Fatal("logout revoked another device binding")
	}
	f.request(t, "POST", "/api/v1/auth/logout", fmt.Sprintf(`{"refresh_token":%q}`, next.RefreshToken), next.AccessToken, 204)
	f.request(t, "POST", "/api/v1/auth/logout", fmt.Sprintf(`{"refresh_token":%q}`, next.RefreshToken), next.AccessToken, 204)
	f.s.pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM push_subscriptions WHERE id=$1`, sub.ID).Scan(&revoked)
	if !revoked {
		t.Fatal("logout retained push binding")
	}
	f.request(t, "POST", "/api/v1/push/subscriptions", body, bt.AccessToken, 200)
	adminLogin := f.request(t, "POST", "/api/v1/admin/auth/login", `{"username":"operator","password":"admin-pass123"}`, "", 200)
	adminTokens := decodeSession(t, adminLogin)
	refreshed := f.request(t, "POST", "/api/v1/admin/auth/refresh", fmt.Sprintf(`{"refresh_token":%q}`, adminTokens.RefreshToken), "", 200)
	adminTokens = decodeSession(t, refreshed)
	f.request(t, "POST", "/api/v1/admin/auth/logout", fmt.Sprintf(`{"refresh_token":%q}`, adminTokens.RefreshToken), adminTokens.AccessToken, 204)
	f.request(t, "POST", "/api/v1/admin/auth/logout", fmt.Sprintf(`{"refresh_token":%q}`, adminTokens.RefreshToken), adminTokens.AccessToken, 204)
	f.request(t, "GET", "/api/v1/admin/reports", "", adminTokens.AccessToken, 401)
}
func bytesEqual(a, b []byte) bool { return string(a) == string(b) }

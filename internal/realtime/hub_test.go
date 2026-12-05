package realtime

import (
	"context"
	"errors"
	"github.com/coder/websocket"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeIdentity struct {
	revoked atomic.Bool
	expires time.Time
}

func (f *fakeIdentity) VerifyAccess(ctx context.Context, token string) (domain.Principal, time.Time, error) {
	if token != "valid" || f.revoked.Load() {
		return domain.Principal{}, time.Time{}, errors.New("unauthorized")
	}
	return domain.Principal{ID: "user", Kind: "user"}, f.expires, nil
}
func TestTicketsAudienceAndShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ids := &fakeIdentity{expires: time.Now().Add(time.Hour)}
	h := New(ids, []string{"https://pulse.test"})
	server := httptest.NewServer(http.HandlerFunc(h.Upgrade))
	defer server.Close()
	defer h.Close()
	dial := func(ticket, origin string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"?ticket="+ticket, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{origin}}})
	}
	key, _, e := h.Ticket(ctx, "valid")
	if e != nil {
		t.Fatal(e)
	}
	if _, r, e := dial(key, "https://evil.test"); e == nil || r.StatusCode != 403 {
		t.Fatal("unapproved Origin accepted")
	}
	c, _, e := dial(key, "https://pulse.test")
	if e != nil {
		t.Fatal(e)
	}
	defer c.CloseNow()
	if _, r, e := dial(key, "https://pulse.test"); e == nil || r.StatusCode != 401 {
		t.Fatal("ticket reuse")
	}
	key, _, _ = h.Ticket(ctx, "valid")
	h.mu.Lock()
	v := h.tickets[key]
	v.Expires = time.Now().Add(-time.Second)
	h.tickets[key] = v
	h.mu.Unlock()
	if _, r, e := dial(key, "https://pulse.test"); e == nil || r.StatusCode != 401 {
		t.Fatal("expired ticket")
	}
	foreign := "other"
	h.Publish(ctx, domain.Event{ID: "foreign", UserID: &foreign})
	owner := "user"
	h.Publish(ctx, domain.Event{ID: "own", UserID: &owner})
	_, data, e := c.Read(ctx)
	if e != nil || !strings.Contains(string(data), "own") {
		t.Fatal("audience leak or lost event", string(data), e)
	}
	h.Close()
	if _, _, e = c.Read(ctx); e == nil {
		t.Fatal("shutdown left socket open")
	}
}
func TestSlowClientAndLogout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := New(&fakeIdentity{expires: time.Now().Add(time.Hour)}, nil)
	c := &client{principal: domain.Principal{ID: "user", Kind: "user"}, queue: make(chan domain.Event, 1), cancel: cancel}
	h.clients[c] = true
	u := "user"
	h.Publish(ctx, domain.Event{UserID: &u})
	h.Publish(ctx, domain.Event{UserID: &u})
	select {
	case <-ctx.Done():
	default:
		t.Fatal("slow consumer was not disconnected")
	}
	ids := &fakeIdentity{expires: time.Now().Add(time.Hour)}
	h = New(ids, []string{"https://pulse.test"})
	server := httptest.NewServer(http.HandlerFunc(h.Upgrade))
	defer server.Close()
	defer h.Close()
	key, _, _ := h.Ticket(context.Background(), "valid")
	cctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
	defer stop()
	conn, _, e := websocket.Dial(cctx, "ws"+strings.TrimPrefix(server.URL, "http")+"?ticket="+key, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{"https://pulse.test"}}})
	if e != nil {
		t.Fatal(e)
	}
	defer conn.CloseNow()
	ids.revoked.Store(true)
	if _, _, e = conn.Read(cctx); e == nil {
		t.Fatal("revoked session socket survived")
	}
}
func TestOpenSocketExpiresWithAccess(t *testing.T) {
	ids := &fakeIdentity{expires: time.Now().Add(500 * time.Millisecond)}
	h := New(ids, []string{"https://pulse.test"})
	server := httptest.NewUnstartedServer(http.HandlerFunc(h.Upgrade))
	server.Config.ReadTimeout = 50 * time.Millisecond
	server.Config.WriteTimeout = 50 * time.Millisecond
	server.Start()
	defer server.Close()
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	key, _, e := h.Ticket(ctx, "valid")
	if e != nil {
		t.Fatal(e)
	}
	conn, _, e := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"?ticket="+key, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{"https://pulse.test"}}})
	if e != nil {
		t.Fatal(e)
	}
	defer conn.CloseNow()
	time.Sleep(100 * time.Millisecond)
	user := "user"
	h.Publish(ctx, domain.Event{ID: "alive", UserID: &user})
	if _, _, e = conn.Read(ctx); e != nil {
		t.Fatal("HTTP timeout truncated upgraded socket", e)
	}
	if _, _, e = conn.Read(ctx); e == nil {
		t.Fatal("socket survived access expiry")
	}
}

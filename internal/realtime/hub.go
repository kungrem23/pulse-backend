// Package realtime provides an in-process, bounded event hub and one-use tickets.
package realtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"github.com/coder/websocket"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/transport/http/httpx"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type ticket struct {
	Token                  string
	Principal              domain.Principal
	Expires, AccessExpires time.Time
}
type client struct {
	principal domain.Principal
	queue     chan domain.Event
	cancel    context.CancelFunc
}
type Hub struct {
	Allowed  func(context.Context, domain.Event) (bool, error)
	mu       sync.Mutex
	wg       sync.WaitGroup
	tickets  map[string]ticket
	clients  map[*client]bool
	identity domain.RealtimeIdentity
	origins  map[string]bool
	closed   bool
}

func New(identity domain.RealtimeIdentity, origins []string) *Hub {
	h := &Hub{tickets: map[string]ticket{}, clients: map[*client]bool{}, identity: identity, origins: map[string]bool{}}
	for _, o := range origins {
		h.origins[o] = true
	}
	return h
}
func (h *Hub) Ticket(ctx context.Context, raw string) (string, time.Time, error) {
	p, expiry, e := h.identity.VerifyAccess(ctx, raw)
	if e != nil {
		return "", time.Time{}, e
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for k, v := range h.tickets {
		if !v.Expires.After(now) {
			delete(h.tickets, k)
		}
	}
	if h.closed || len(h.tickets) >= 10000 {
		return "", time.Time{}, errors.New("ticket capacity exhausted")
	}
	b := make([]byte, 32)
	if _, e = rand.Read(b); e != nil {
		return "", time.Time{}, e
	}
	key := base64.RawURLEncoding.EncodeToString(b)
	end := now.Add(30 * time.Second)
	if expiry.Before(end) {
		end = expiry
	}
	h.tickets[key] = ticket{Token: raw, Principal: p, Expires: end, AccessExpires: expiry}
	return key, end, nil
}
func (h *Hub) Upgrade(w http.ResponseWriter, r *http.Request) {
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || len(q) != 1 || len(q["ticket"]) != 1 || !h.origins[r.Header.Get("Origin")] {
		httpx.Error(w, 403, "origin or ticket rejected")
		return
	}
	key := q.Get("ticket")
	h.mu.Lock()
	t, ok := h.tickets[key]
	delete(h.tickets, key)
	closed := h.closed
	h.mu.Unlock()
	if !ok || closed || !t.Expires.After(time.Now()) {
		httpx.Error(w, 401, "invalid realtime ticket")
		return
	}
	if _, _, e := h.identity.VerifyAccess(r.Context(), t.Token); e != nil {
		httpx.Error(w, 401, "session expired")
		return
	}
	conn, e := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if e != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1024)
	// The enclosing HTTP server's request write deadline must not truncate sockets.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	ctx, cancel := context.WithDeadline(context.Background(), t.AccessExpires)
	defer cancel()
	ctx = conn.CloseRead(ctx)
	c := &client{principal: t.Principal, queue: make(chan domain.Event, 64), cancel: cancel}
	h.mu.Lock()
	if h.closed || len(h.clients) >= 10000 {
		h.mu.Unlock()
		return
	}
	h.clients[c] = true
	h.wg.Add(1)
	h.mu.Unlock()
	defer func() { conn.CloseNow(); h.mu.Lock(); delete(h.clients, c); h.mu.Unlock(); h.wg.Done() }()
	validate := time.NewTicker(time.Second)
	defer validate.Stop()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-validate.C:
			if _, _, e = h.identity.VerifyAccess(ctx, t.Token); e != nil {
				return
			}
		case <-heartbeat.C:
			pingCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			e = conn.Ping(pingCtx)
			stop()
			if e != nil {
				return
			}
		case event := <-c.queue:
			if h.Allowed != nil {
				allowed, err := h.Allowed(ctx, event)
				if err != nil || !allowed {
					continue
				}
			}
			if _, _, e = h.identity.VerifyAccess(ctx, t.Token); e != nil {
				return
			}
			writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			e = conn.Write(writeCtx, websocket.MessageText, event.Payload())
			stop()
			if e != nil {
				return
			}
		}
	}
}
func (h *Hub) Publish(ctx context.Context, e domain.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if (e.AdminAudience && c.principal.Kind == "admin") || (!e.AdminAudience && e.UserID != nil && c.principal.Kind == "user" && c.principal.ID == *e.UserID) {
			select {
			case c.queue <- e:
			default:
				c.cancel()
			}
		}
	}
}
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	clear(h.tickets)
	for c := range h.clients {
		c.cancel()
	}
	h.mu.Unlock()
	h.wg.Wait()
}

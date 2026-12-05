package release

import (
	"context"
	"errors"
	"github.com/kungrem23/pulse-backend/internal/app/adminauth"
	"github.com/kungrem23/pulse-backend/internal/app/identity"
	app "github.com/kungrem23/pulse-backend/internal/app/release"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"github.com/kungrem23/pulse-backend/internal/realtime"
	"github.com/kungrem23/pulse-backend/internal/transport/http/httpx"
	"github.com/kungrem23/pulse-backend/internal/transport/http/middleware"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Handler struct {
	Service  *app.Service
	Identity *identity.Service
	Admin    *adminauth.Persistent
	Hub      *realtime.Hub
}
type action func(*http.Request, domain.Principal) (any, error)

func rawToken(r *http.Request) string {
	a, b, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(a, "Bearer") {
		return ""
	}
	return b
}
func (h *Handler) Require(kind string, next http.Handler) http.Handler {
	return h.wrap(kind, 0, func(r *http.Request, p domain.Principal) (any, error) {
		next.ServeHTTP(r.Context().Value(writerKey{}).(http.ResponseWriter), r.WithContext(middleware.WithUserID(r.Context(), p.ID)))
		return nil, nil
	})
}

type writerKey struct{}

func (h *Handler) wrap(kind string, status int, fn action) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verify := h.Identity.VerifyAccess
		if strings.HasSuffix(r.URL.Path, "/auth/logout") {
			verify = h.Identity.VerifyLogoutAccess
		}
		p, _, e := verify(r.Context(), rawToken(r))
		if e != nil {
			if errors.Is(e, identity.ErrUnauthorized) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				httpx.Error(w, 401, "authentication required")
			} else {
				httpx.Error(w, 500, "internal server error")
			}
			return
		}
		if kind != "" && p.Kind != kind {
			httpx.Error(w, 403, "principal forbidden")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), writerKey{}, w))
		v, e := fn(r, p)
		if e != nil {
			writeError(w, e)
			return
		}
		if status == 0 {
			return
		}
		if status == 204 {
			w.WriteHeader(204)
			return
		}
		httpx.WriteJSON(w, status, v)
	})
}
func writeError(w http.ResponseWriter, e error) {
	switch {
	case errors.Is(e, domain.ErrContentRejected):
		httpx.ErrorCode(w, 422, "content_rejected", domain.ErrContentRejected.Error())
	case errors.Is(e, domain.ErrNotFound):
		httpx.Error(w, 404, "resource not found")
	case errors.Is(e, domain.ErrForbidden):
		httpx.Error(w, 403, "operation forbidden")
	case errors.Is(e, domain.ErrConflict):
		httpx.Error(w, 409, "resource or request conflicts with existing state")
	case errors.Is(e, domain.ErrInvalidCursor), errors.Is(e, domain.ErrInvalidLimit), errors.Is(e, errQuery):
		httpx.Error(w, 400, "invalid query parameters")
	case errors.Is(e, domain.ErrValidation):
		httpx.Error(w, 422, "invalid request values")
	case errors.Is(e, errBody):
		httpx.Error(w, 400, "invalid request body")
	case errors.Is(e, adminauth.ErrInvalidCredentials):
		httpx.Error(w, 401, "invalid session credential")
	default:
		httpx.Error(w, 500, "internal server error")
	}
}

var errBody = errors.New("invalid body")
var errQuery = errors.New("invalid query")

func decode(r *http.Request, v any) error {
	if httpx.DecodeJSON(r, v) != nil {
		return errBody
	}
	return nil
}
func page[T any](p domain.Page[T]) any {
	v := map[string]any{"items": p.Items}
	if p.NextCursor != "" {
		v["next_cursor"] = p.NextCursor
	}
	return v
}
func params(r *http.Request, extra string) (domain.PageRequest, string, error) {
	q, e := httpx.ParsePageRequest(r)
	if extra == "" {
		return q, "", e
	}
	values, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return q, "", errQuery
	}
	if items, exists := values[extra]; exists && (len(items) != 1 || items[0] == "") {
		return q, "", errQuery
	}
	x := values.Get(extra)
	values.Del(extra)
	clone := r.Clone(r.Context())
	u := *r.URL
	u.RawQuery = values.Encode()
	clone.URL = &u
	q, e = httpx.ParsePageRequest(clone)
	if e != nil {
		return q, x, errQuery
	}
	return q, x, nil
}
func (h *Handler) Register(mux *http.ServeMux) {
	add := func(method, path, kind string, status int, fn action) {
		mux.Handle(method+" "+path, h.wrap(kind, status, fn))
	}
	add("GET", "/api/v1/auth/state", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		u, e := h.Identity.State(r.Context(), p)
		return map[string]any{"user": u, "access_scope": func() string {
			if u.IsBlocked {
				return "support"
			}
			return "full"
		}()}, e
	})
	mux.HandleFunc("POST /api/v1/admin/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			RefreshToken string `json:"refresh_token"`
		}
		if e := decode(r, &c); e != nil {
			writeError(w, e)
			return
		}
		v, e := h.Admin.Refresh(r.Context(), c.RefreshToken)
		if e != nil {
			writeError(w, e)
			return
		}
		httpx.WriteJSON(w, 200, session(v))
	})
	add("POST", "/api/v1/admin/auth/logout", "admin", 204, func(r *http.Request, p domain.Principal) (any, error) {
		var c struct {
			RefreshToken string `json:"refresh_token"`
		}
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		return nil, h.Admin.Logout(r.Context(), p.ID, c.RefreshToken)
	})
	add("POST", "/api/v1/support", "user", 200, func(r *http.Request, p domain.Principal) (any, error) { return h.Service.Support(r.Context(), p.ID) })
	for _, route := range []struct{ path, kind string }{{"/api/v1/conversations", "user"}, {"/api/v1/admin/support", "admin"}} {
		add("GET", route.path, route.kind, 200, func(r *http.Request, p domain.Principal) (any, error) {
			q, _, e := params(r, "")
			if e != nil {
				return nil, errQuery
			}
			v, e := h.Service.Conversations(r.Context(), p, q)
			return page(v), e
		})
	}
	add("GET", "/api/v1/conversations/{conversationID}", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		return h.Service.Conversation(r.Context(), p, r.PathValue("conversationID"))
	})
	for _, prefix := range []string{"/api/v1", "/api/v1/admin"} {
		kind := "user"
		if strings.Contains(prefix, "admin") {
			kind = "admin"
		}
		base := prefix + "/conversations/{conversationID}"
		add("GET", base+"/messages", kind, 200, func(r *http.Request, p domain.Principal) (any, error) {
			q, a, e := params(r, "after_sequence")
			if e != nil {
				return nil, e
			}
			after := int64(-1)
			if a != "" {
				after, e = strconv.ParseInt(a, 10, 64)
				if e != nil || after < 0 {
					return nil, errQuery
				}
			}
			v, e := h.Service.Messages(r.Context(), p, r.PathValue("conversationID"), q, after)
			return page(v), e
		})
		add("POST", base+"/messages", kind, 201, func(r *http.Request, p domain.Principal) (any, error) {
			var c struct {
				Text            string  `json:"text"`
				ReplyToID       *string `json:"reply_to_id"`
				ClientMessageID string  `json:"client_message_id"`
			}
			if e := decode(r, &c); e != nil {
				return nil, e
			}
			return h.Service.Send(r.Context(), domain.SendMessage{Principal: p, ConversationID: r.PathValue("conversationID"), Text: c.Text, ReplyToID: c.ReplyToID, ClientMessageID: c.ClientMessageID})
		})
		add("PUT", base+"/read", kind, 200, func(r *http.Request, p domain.Principal) (any, error) {
			var c struct {
				MessageID string `json:"message_id"`
			}
			if e := decode(r, &c); e != nil {
				return nil, e
			}
			seq, e := h.Service.Read(r.Context(), p, r.PathValue("conversationID"), c.MessageID)
			return map[string]any{"sequence": seq}, e
		})
	}
	add("DELETE", "/api/v1/matches/{matchID}", "user", 204, func(r *http.Request, p domain.Principal) (any, error) {
		return nil, h.Service.Close(r.Context(), p.ID, r.PathValue("matchID"))
	})
	add("POST", "/api/v1/reports", "user", 201, func(r *http.Request, p domain.Principal) (any, error) {
		u, e := h.Identity.State(r.Context(), p)
		if e != nil {
			return nil, e
		}
		if u.IsBlocked {
			return nil, domain.ErrForbidden
		}
		var c struct {
			ToUserID string `json:"to_user_id"`
			Reason   string `json:"reason"`
			Comment  string `json:"comment"`
		}
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		return h.Service.Report(r.Context(), domain.Report{FromUserID: p.ID, ToUserID: c.ToUserID, Reason: c.Reason, Comment: c.Comment})
	})
	add("GET", "/api/v1/admin/reports", "admin", 200, func(r *http.Request, p domain.Principal) (any, error) {
		q, status, e := params(r, "status")
		if e != nil {
			return nil, e
		}
		v, e := h.Service.Reports(r.Context(), p, status, q)
		return page(v), e
	})
	add("PATCH", "/api/v1/admin/reports/{reportID}", "admin", 200, func(r *http.Request, p domain.Principal) (any, error) {
		var c struct {
			Status     string `json:"status"`
			Resolution string `json:"resolution"`
			Comment    string `json:"comment"`
		}
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		e := h.Service.Process(r.Context(), domain.ReportProcess{Principal: p, ReportID: r.PathValue("reportID"), Status: c.Status, Resolution: c.Resolution, Comment: c.Comment})
		if e != nil {
			return nil, e
		}
		return h.Service.ReportByID(r.Context(), p, r.PathValue("reportID"))
	})
	add("GET", "/api/v1/admin/users/{userID}", "admin", 200, func(r *http.Request, p domain.Principal) (any, error) {
		return h.Service.Inspect(r.Context(), p, r.PathValue("userID"))
	})
	for _, name := range []string{"block", "unblock", "hide", "unhide"} {
		name := name
		status := 204
		if name == "block" {
			status = 200
		}
		add("POST", "/api/v1/admin/users/{userID}/"+name, "admin", status, func(r *http.Request, p domain.Principal) (any, error) {
			var c struct {
				Reason string `json:"reason"`
			}
			if e := decode(r, &c); e != nil {
				return nil, e
			}
			e := h.Service.Action(r.Context(), domain.UserAction{Principal: p, UserID: r.PathValue("userID"), Action: name, Reason: c.Reason})
			if e != nil {
				return nil, e
			}
			return map[string]any{"user_id": r.PathValue("userID"), "is_blocked": name == "block"}, nil
		})
	}
	add("POST", "/api/v1/admin/users/{userID}/messages", "admin", 201, func(r *http.Request, p domain.Principal) (any, error) {
		var c struct {
			Message         string `json:"message"`
			ClientMessageID string `json:"client_message_id"`
		}
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		if !app.ValidID(r.PathValue("userID")) {
			return nil, domain.ErrValidation
		}
		v, e := h.Service.Support(r.Context(), r.PathValue("userID"))
		if e != nil {
			return nil, e
		}
		m, e := h.Service.Send(r.Context(), domain.SendMessage{Principal: p, ConversationID: v.ID, Text: c.Message, ClientMessageID: c.ClientMessageID})
		return map[string]any{"conversation_id": v.ID, "message": m}, e
	})
	add("POST", "/api/v1/admin/users/{userID}/notifications", "admin", 202, func(r *http.Request, p domain.Principal) (any, error) {
		var c struct {
			Title   string `json:"title"`
			Message string `json:"message"`
		}
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		id, e := h.Service.Notify(r.Context(), p, r.PathValue("userID"), c.Title, c.Message)
		return map[string]any{"notification_id": id, "status": "accepted"}, e
	})
	add("GET", "/api/v1/notifications", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		q, _, e := params(r, "")
		if e != nil {
			return nil, errQuery
		}
		v, e := h.Service.Notifications(r.Context(), p, q)
		return page(v), e
	})
	add("PUT", "/api/v1/notifications/{notificationID}/read", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		return h.Service.ReadNotification(r.Context(), p, r.PathValue("notificationID"))
	})
	add("GET", "/api/v1/push/public-key", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		return map[string]string{"public_key": h.Service.PublicKey()}, nil
	})
	add("POST", "/api/v1/push/subscriptions", "user", 200, func(r *http.Request, p domain.Principal) (any, error) {
		var c domain.SubscriptionInput
		if e := decode(r, &c); e != nil {
			return nil, e
		}
		return h.Service.Subscribe(r.Context(), p, c)
	})
	add("DELETE", "/api/v1/push/subscriptions/{subscriptionID}", "user", 204, func(r *http.Request, p domain.Principal) (any, error) {
		return nil, h.Service.Unsubscribe(r.Context(), p, r.PathValue("subscriptionID"))
	})
	if h.Hub != nil {
		for _, route := range []struct{ path, kind string }{{"/api/v1/realtime/tickets", "user"}, {"/api/v1/admin/realtime/tickets", "admin"}} {
			add("POST", route.path, route.kind, 201, func(r *http.Request, p domain.Principal) (any, error) {
				key, end, e := h.Hub.Ticket(r.Context(), rawToken(r))
				return map[string]any{"ticket": key, "expires_at": end, "url": "/api/v1/realtime"}, e
			})
		}
		mux.HandleFunc("GET /api/v1/realtime", h.Hub.Upgrade)
	}
}
func session(v adminauth.Session) any {
	return map[string]any{"access_token": v.AccessToken, "refresh_token": v.RefreshToken, "access_expires_at": v.AccessExpiresAt, "refresh_expires_at": v.RefreshExpiresAt, "token_type": "Bearer"}
}

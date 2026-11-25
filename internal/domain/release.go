package domain

import (
	"context"
	"encoding/json"
	"time"
)

type Principal struct {
	SessionKey string
	ID         string
	Kind       string
}
type ConversationView struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Status       string     `json:"status"`
	Title        string     `json:"title"`
	MatchID      *string    `json:"match_id,omitempty"`
	Peer         *Peer      `json:"peer,omitempty"`
	LastMessage  *Message   `json:"last_message,omitempty"`
	UnreadCount  int        `json:"unread_count"`
	CreatedAt    time.Time  `json:"created_at"`
	LastActivity time.Time  `json:"last_activity"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
}
type Peer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type SendMessage struct {
	ConversationID  string
	Principal       Principal
	Text            string
	ReplyToID       *string
	ClientMessageID string
}
type Notification struct {
	ID         string     `json:"id"`
	UserID     string     `json:"-"`
	Type       string     `json:"type"`
	ResourceID string     `json:"resource_id"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"created_at"`
	ReadAt     *time.Time `json:"read_at,omitempty"`
}
type Subscription struct {
	ID       string `json:"id"`
	UserID   string `json:"-"`
	Endpoint string `json:"-"`
	P256DH   string `json:"-"`
	Auth     string `json:"-"`
}
type SubscriptionInput struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}
type UserAction struct {
	Principal Principal
	UserID    string
	Action    string
	Reason    string
	ReportID  *string
}
type ReportProcess struct {
	Principal  Principal
	ReportID   string
	Status     string
	Resolution string
	Comment    string
}
type Audit struct {
	ID        string    `json:"id"`
	AdminID   string    `json:"admin_id"`
	Action    string    `json:"action"`
	Reason    string    `json:"reason"`
	ReportID  *string   `json:"report_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}
type AdminUserView struct {
	User        User          `json:"user"`
	Profile     *Profile      `json:"profile,omitempty"`
	Photos      []PublicPhoto `json:"photos"`
	ReportCount int           `json:"report_count"`
	Audit       []Audit       `json:"audit"`
}
type PublicPhoto struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	Position int16  `json:"position"`
}
type Event struct {
	ActorID        *string   `json:"actor_id,omitempty"`
	ActorKind      *string   `json:"actor_type,omitempty"`
	Version        int       `json:"version"`
	ID             string    `json:"event_id"`
	Type           string    `json:"type"`
	ResourceID     string    `json:"resource_id"`
	ConversationID *string   `json:"conversation_id,omitempty"`
	Sequence       *int64    `json:"sequence,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UserID         *string   `json:"-"`
	AdminAudience  bool      `json:"-"`
	LeaseToken     string    `json:"-"`
	Attempts       int       `json:"-"`
}

func (e Event) Payload() []byte { b, _ := json.Marshal(e); return b }

type ReleaseRepository interface {
	Conversations(context.Context, Principal, PageQuery) (PageResult[ConversationView], error)
	Conversation(context.Context, Principal, string) (ConversationView, error)
	Support(context.Context, string) (ConversationView, error)
	Messages(context.Context, Principal, string, PageQuery, int64) (PageResult[Message], error)
	Send(context.Context, SendMessage) (Message, error)
	Read(context.Context, Principal, string, string) (int64, error)
	Close(context.Context, string, string) error
	CreateReport(context.Context, Report) (Report, error)
	Reports(context.Context, string, PageQuery) (PageResult[Report], error)
	ProcessReport(context.Context, ReportProcess) error
	Report(context.Context, string) (Report, error)
	Action(context.Context, UserAction) error
	Inspect(context.Context, string) (AdminUserView, error)
	Notify(context.Context, Principal, string, string, string) (string, error)
	Notifications(context.Context, string, PageQuery) (PageResult[Notification], error)
	ReadNotification(context.Context, string, string) (Notification, error)
	Subscribe(context.Context, string, string, SubscriptionInput) (Subscription, error)
	Unsubscribe(context.Context, string, string) error
}

type RealtimeIdentity interface {
	VerifyAccess(context.Context, string) (Principal, time.Time, error)
}
type PushSender interface {
	Send(context.Context, Subscription, []byte) (int, error)
	Validate(SubscriptionInput) error
	PublicKey() string
}
type DeliveryRepository interface {
	Claim(context.Context) ([]Event, error)
	PendingRealtime(context.Context) ([]Event, error)
	RealtimeDone(context.Context, string) error
	EventAllowed(context.Context, Event) (bool, error)
	Subscriptions(context.Context, Event) ([]Subscription, error)
	DeliveryDone(context.Context, Event, string) error
	SubscriptionAllowed(context.Context, Event, Subscription) (bool, error)
	FinishEvent(context.Context, Event, bool) error
	RevokeSubscription(context.Context, string) error
}

// Package release coordinates chat, support, moderation and notification use cases.
package release

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/kungrem23/pulse-backend/internal/app/pagination"
	"github.com/kungrem23/pulse-backend/internal/domain"
)

type Service struct {
	repo    domain.ReleaseRepository
	policy  domain.TextPolicy
	push    domain.PushSender
	photos  domain.PhotoRepository
	storage domain.PhotoStorage
}

func New(repo domain.ReleaseRepository, policy domain.TextPolicy, push domain.PushSender, photos domain.PhotoRepository, storage domain.PhotoStorage) *Service {
	return &Service{repo, policy, push, photos, storage}
}
func ValidID(id string) bool {
	u, e := uuid.Parse(id)
	return e == nil && u.String() == strings.ToLower(id)
}
func checkIDs(ids ...string) error {
	for _, id := range ids {
		if !ValidID(id) {
			return domain.ErrValidation
		}
	}
	return nil
}
func (s *Service) checkText(text string, max int) error {
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > max {
		return domain.ErrValidation
	}
	if s.policy == nil {
		return errors.New("text policy unavailable")
	}
	return s.policy.Check(text)
}
func pageQuery(p domain.Principal, r domain.PageRequest, scope string) (domain.PageQuery, error) {
	return pagination.Parse(r, pagination.Scope(scope), p.ID)
}
func finish[T any](items domain.PageResult[T], q domain.PageQuery, p domain.Principal, scope string, pos func(T) domain.PagePosition) (domain.Page[T], error) {
	out := domain.Page[T]{Items: items.Items}
	if out.Items == nil {
		out.Items = []T{}
	}
	if items.HasMore && len(items.Items) > 0 {
		c, e := pagination.Encode(pos(items.Items[len(items.Items)-1]), pagination.Scope(scope), p.ID)
		if e != nil {
			return out, e
		}
		out.NextCursor = c
	}
	return out, nil
}
func (s *Service) Conversations(ctx context.Context, p domain.Principal, r domain.PageRequest) (domain.Page[domain.ConversationView], error) {
	q, e := pageQuery(p, r, "conversations")
	if e != nil {
		return domain.Page[domain.ConversationView]{}, e
	}
	v, e := s.repo.Conversations(ctx, p, q)
	if e != nil {
		return domain.Page[domain.ConversationView]{}, e
	}
	return finish(v, q, p, "conversations", func(v domain.ConversationView) domain.PagePosition {
		return domain.PagePosition{ID: v.ID, CreatedAt: v.LastActivity}
	})
}
func (s *Service) Conversation(ctx context.Context, p domain.Principal, id string) (domain.ConversationView, error) {
	if e := checkIDs(id); e != nil {
		return domain.ConversationView{}, e
	}
	return s.repo.Conversation(ctx, p, id)
}
func (s *Service) Support(ctx context.Context, user string) (domain.ConversationView, error) {
	return s.repo.Support(ctx, user)
}
func (s *Service) Messages(ctx context.Context, p domain.Principal, id string, r domain.PageRequest, after int64) (domain.Page[domain.Message], error) {
	if e := checkIDs(id); e != nil {
		return domain.Page[domain.Message]{}, e
	}
	if after < -1 || after >= 0 && r.Cursor != "" {
		return domain.Page[domain.Message]{}, domain.ErrValidation
	}
	if r.Limit == 0 {
		r.Limit = 50
	}
	scope := "messages:" + id
	q, e := pageQuery(p, r, scope)
	if e != nil {
		return domain.Page[domain.Message]{}, e
	}
	v, e := s.repo.Messages(ctx, p, id, q, after)
	if e != nil {
		return domain.Page[domain.Message]{}, e
	}
	if after >= 0 {
		return domain.Page[domain.Message]{Items: v.Items}, nil
	}
	return finish(v, q, p, scope, func(v domain.Message) domain.PagePosition {
		return domain.PagePosition{ID: v.ID, CreatedAt: v.CreatedAt}
	})
}
func (s *Service) Send(ctx context.Context, c domain.SendMessage) (domain.Message, error) {
	if e := checkIDs(c.ConversationID, c.ClientMessageID); e != nil {
		return domain.Message{}, e
	}
	if c.ReplyToID != nil {
		if e := checkIDs(*c.ReplyToID); e != nil {
			return domain.Message{}, e
		}
		canonical := uuid.MustParse(*c.ReplyToID).String()
		c.ReplyToID = &canonical
	}
	if !utf8.ValidString(c.Text) || strings.TrimSpace(c.Text) == "" || utf8.RuneCountInString(c.Text) > 2000 {
		return domain.Message{}, domain.ErrValidation
	}
	return s.repo.Send(ctx, c)
}
func (s *Service) Read(ctx context.Context, p domain.Principal, id, msg string) (int64, error) {
	if e := checkIDs(id, msg); e != nil {
		return 0, e
	}
	return s.repo.Read(ctx, p, id, msg)
}
func (s *Service) Close(ctx context.Context, user, id string) error {
	if e := checkIDs(id); e != nil {
		return e
	}
	return s.repo.Close(ctx, user, id)
}
func (s *Service) Report(ctx context.Context, c domain.Report) (domain.Report, error) {
	if e := checkIDs(c.ToUserID); e != nil {
		return domain.Report{}, e
	}
	if c.FromUserID == c.ToUserID || utf8.RuneCountInString(c.Comment) > 1000 {
		return domain.Report{}, domain.ErrValidation
	}
	switch c.Reason {
	case "spam", "harassment", "inappropriate_content", "fake_profile", "underage", "other":
	default:
		return domain.Report{}, domain.ErrValidation
	}
	return s.repo.CreateReport(ctx, c)
}
func (s *Service) Reports(ctx context.Context, p domain.Principal, status string, r domain.PageRequest) (domain.Page[domain.Report], error) {
	if p.Kind != "admin" {
		return domain.Page[domain.Report]{}, domain.ErrForbidden
	}
	switch status {
	case "", "pending", "processed", "rejected":
	default:
		return domain.Page[domain.Report]{}, domain.ErrValidation
	}
	q, e := pageQuery(p, r, "reports")
	if e != nil {
		return domain.Page[domain.Report]{}, e
	}
	v, e := s.repo.Reports(ctx, status, q)
	if e != nil {
		return domain.Page[domain.Report]{}, e
	}
	return finish(v, q, p, "reports", func(v domain.Report) domain.PagePosition {
		return domain.PagePosition{ID: v.ID, CreatedAt: v.CreatedAt}
	})
}
func (s *Service) Process(ctx context.Context, c domain.ReportProcess) error {
	if c.Principal.Kind != "admin" {
		return domain.ErrForbidden
	}
	if e := checkIDs(c.ReportID); e != nil {
		return e
	}
	if utf8.RuneCountInString(c.Comment) > 1000 || (c.Status != "processed" && c.Status != "rejected") {
		return domain.ErrValidation
	}
	switch c.Resolution {
	case "no_action", "user_warned", "user_blocked", "content_removed":
	default:
		return domain.ErrValidation
	}
	if c.Status == "rejected" && c.Resolution != "no_action" {
		return domain.ErrValidation
	}
	return s.repo.ProcessReport(ctx, c)
}
func (s *Service) Action(ctx context.Context, c domain.UserAction) error {
	if c.Principal.Kind != "admin" {
		return domain.ErrForbidden
	}
	if e := checkIDs(c.UserID); e != nil {
		return e
	}
	if strings.TrimSpace(c.Reason) == "" || utf8.RuneCountInString(c.Reason) > 1000 {
		return domain.ErrValidation
	}
	switch c.Action {
	case "block", "unblock", "hide", "unhide":
	default:
		return domain.ErrValidation
	}
	return s.repo.Action(ctx, c)
}
func (s *Service) Inspect(ctx context.Context, p domain.Principal, id string) (domain.AdminUserView, error) {
	if p.Kind != "admin" {
		return domain.AdminUserView{}, domain.ErrForbidden
	}
	if e := checkIDs(id); e != nil {
		return domain.AdminUserView{}, e
	}
	v, e := s.repo.Inspect(ctx, id)
	if e != nil {
		return v, e
	}
	ph, e := s.photos.ByUserID(ctx, id)
	if e != nil {
		return v, e
	}
	v.Photos = []domain.PublicPhoto{}
	for _, ph := range ph {
		url, e := s.storage.URL(ctx, ph.ObjectKey)
		if e != nil {
			return v, e
		}
		v.Photos = append(v.Photos, domain.PublicPhoto{ID: ph.ID, URL: url, Position: ph.Position})
	}
	return v, nil
}
func (s *Service) Notify(ctx context.Context, p domain.Principal, id, title, body string) (string, error) {
	if p.Kind != "admin" {
		return "", domain.ErrForbidden
	}
	if e := checkIDs(id); e != nil {
		return "", e
	}
	if e := s.checkText(title, 120); e != nil {
		return "", e
	}
	if e := s.checkText(body, 1000); e != nil {
		return "", e
	}
	return s.repo.Notify(ctx, p, id, title, body)
}
func (s *Service) Notifications(ctx context.Context, p domain.Principal, r domain.PageRequest) (domain.Page[domain.Notification], error) {
	if p.Kind != "user" {
		return domain.Page[domain.Notification]{}, domain.ErrForbidden
	}
	q, e := pageQuery(p, r, "notifications")
	if e != nil {
		return domain.Page[domain.Notification]{}, e
	}
	v, e := s.repo.Notifications(ctx, p.ID, q)
	if e != nil {
		return domain.Page[domain.Notification]{}, e
	}
	return finish(v, q, p, "notifications", func(v domain.Notification) domain.PagePosition {
		return domain.PagePosition{ID: v.ID, CreatedAt: v.CreatedAt}
	})
}
func (s *Service) ReadNotification(ctx context.Context, p domain.Principal, id string) (domain.Notification, error) {
	if p.Kind != "user" {
		return domain.Notification{}, domain.ErrForbidden
	}
	if e := checkIDs(id); e != nil {
		return domain.Notification{}, e
	}
	return s.repo.ReadNotification(ctx, p.ID, id)
}
func (s *Service) Subscribe(ctx context.Context, p domain.Principal, c domain.SubscriptionInput) (domain.Subscription, error) {
	if p.Kind != "user" {
		return domain.Subscription{}, domain.ErrForbidden
	}
	if s.push == nil {
		return domain.Subscription{}, errors.New("push unavailable")
	}
	if e := s.push.Validate(c); e != nil {
		return domain.Subscription{}, domain.ErrValidation
	}
	return s.repo.Subscribe(ctx, p.ID, p.SessionKey, c)
}
func (s *Service) Unsubscribe(ctx context.Context, p domain.Principal, id string) error {
	if p.Kind != "user" {
		return domain.ErrForbidden
	}
	if e := checkIDs(id); e != nil {
		return e
	}
	return s.repo.Unsubscribe(ctx, p.ID, id)
}
func (s *Service) PublicKey() string {
	if s.push == nil {
		return ""
	}
	return s.push.PublicKey()
}

func (s *Service) ReportByID(ctx context.Context, p domain.Principal, id string) (domain.Report, error) {
	if p.Kind != "admin" {
		return domain.Report{}, domain.ErrForbidden
	}
	if !ValidID(id) {
		return domain.Report{}, domain.ErrValidation
	}
	return s.repo.Report(ctx, id)
}

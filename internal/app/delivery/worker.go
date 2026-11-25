// Package delivery dispatches committed events with leased at-least-once retries.
package delivery

import (
	"context"
	"encoding/json"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"sync"
	"time"
)

type Publisher interface {
	Publish(context.Context, domain.Event)
}
type Worker struct {
	Repo     domain.DeliveryRepository
	Push     domain.PushSender
	Realtime Publisher
}

func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_ = w.dispatchRealtime(ctx)
			}
		}
	}()
	defer wg.Wait()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = w.pushStep(ctx)
		}
	}
}
func (w *Worker) dispatchRealtime(ctx context.Context) error {
	events, e := w.Repo.PendingRealtime(ctx)
	if e != nil {
		return e
	}
	for _, event := range events {
		allowed, e := w.Repo.EventAllowed(ctx, event)
		if e != nil {
			return e
		}
		if allowed && w.Realtime != nil {
			w.Realtime.Publish(ctx, event)
		}
		if e = w.Repo.RealtimeDone(ctx, event.ID); e != nil {
			return e
		}
	}
	return nil
}
func (w *Worker) Step(ctx context.Context) error {
	if e := w.dispatchRealtime(ctx); e != nil {
		return e
	}
	return w.pushStep(ctx)
}
func (w *Worker) pushStep(ctx context.Context) error {
	events, e := w.Repo.Claim(ctx)
	if e != nil {
		return e
	}
	// All claimed rows start together and stop before their 60 second lease expires.
	workCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errors := make(chan error, len(events))
	for _, event := range events {
		wg.Add(1)
		go func(event domain.Event) {
			defer wg.Done()
			if e := w.deliver(workCtx, event); e != nil {
				errors <- e
			}
		}(event)
	}
	wg.Wait()
	close(errors)
	for e := range errors {
		return e
	}
	return nil
}
func (w *Worker) deliver(ctx context.Context, event domain.Event) error {
	allowed, e := w.Repo.EventAllowed(ctx, event)
	if e != nil {
		_ = w.Repo.FinishEvent(ctx, event, false)
		return e
	}
	if !allowed {
		return w.Repo.FinishEvent(ctx, event, true)
	}
	success := true
	if event.Type == "match.created" || event.Type == "message.created" || event.Type == "support.message" || event.Type == "admin.notification" {
		subs, err := w.Repo.Subscriptions(ctx, event)
		if err != nil {
			success = false
		} else {
			for _, sub := range subs {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if w.Push == nil {
					success = false
					continue
				}
				// Recheck account and subscription state immediately before each outbound attempt.
				allowed, err := w.Repo.SubscriptionAllowed(ctx, event, sub)
				if err != nil {
					success = false
					continue
				}
				if !allowed {
					continue
				}
				title := "Новое уведомление Pulse"
				link := "/notifications"
				if event.ConversationID != nil {
					link = "/conversations/" + *event.ConversationID
				}
				payload, _ := json.Marshal(map[string]any{"version": 1, "event_id": event.ID, "tag": event.ID, "type": event.Type, "title": title, "body": "Откройте Pulse", "url": link, "resource_id": event.ResourceID})
				status, err := w.Push.Send(ctx, sub, payload)
				if err != nil || status < 200 || status >= 300 {
					if status == 404 || status == 410 {
						if err = w.Repo.RevokeSubscription(ctx, sub.ID); err != nil {
							success = false
							continue
						}
					} else {
						success = false
						continue
					}
				}
				if err = w.Repo.DeliveryDone(ctx, event, sub.ID); err != nil {
					success = false
				}
			}
		}
	}
	return w.Repo.FinishEvent(ctx, event, success)
}

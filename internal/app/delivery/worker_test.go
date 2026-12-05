package delivery

import (
	"context"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"testing"
)

type devices struct {
	domain.DeliveryRepository
	finished bool
	receipt  string
}

func (d *devices) PendingRealtime(context.Context) ([]domain.Event, error) { return nil, nil }
func (d *devices) Claim(context.Context) ([]domain.Event, error) {
	return []domain.Event{{Type: "support.message"}}, nil
}
func (d *devices) EventAllowed(context.Context, domain.Event) (bool, error) { return true, nil }
func (d *devices) Subscriptions(context.Context, domain.Event) ([]domain.Subscription, error) {
	return []domain.Subscription{{ID: "logged-out"}, {ID: "other-device"}}, nil
}
func (d *devices) SubscriptionAllowed(_ context.Context, _ domain.Event, s domain.Subscription) (bool, error) {
	return s.ID != "logged-out", nil
}
func (d *devices) DeliveryDone(_ context.Context, _ domain.Event, id string) error {
	d.receipt = id
	return nil
}
func (d *devices) FinishEvent(_ context.Context, _ domain.Event, success bool) error {
	d.finished = success
	return nil
}

type pushDevice struct{ sent string }

func (p *pushDevice) Validate(domain.SubscriptionInput) error { return nil }
func (p *pushDevice) PublicKey() string                       { return "public" }
func (p *pushDevice) Send(_ context.Context, s domain.Subscription, _ []byte) (int, error) {
	p.sent = s.ID
	return 201, nil
}
func TestLogoutDuringDeliveryPreservesOtherDevices(t *testing.T) {
	repo := &devices{}
	sender := &pushDevice{}
	worker := Worker{Repo: repo, Push: sender}
	if e := worker.Step(context.Background()); e != nil {
		t.Fatal(e)
	}
	if !repo.finished || repo.receipt != "other-device" || sender.sent != "other-device" {
		t.Fatalf("other device lost its notification: %+v %+v", repo, sender)
	}
}

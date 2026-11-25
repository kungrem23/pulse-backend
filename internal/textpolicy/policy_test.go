package textpolicy

import (
	"errors"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"testing"
)

func TestLiteralPolicy(t *testing.T) {
	p := Default()
	for _, s := range []string{"СУКА!", "предлагаю секс за деньги", "ORAL sex"} {
		if !errors.Is(p.Check(s), domain.ErrContentRejected) {
			t.Errorf("expected rejection: %q", s)
		}
	}
	for _, s := range []string{"сукание ниток", "с0ка", "fu4k", "f u c k", "люблю музыку", "аналитика", "страхуй"} {
		if err := p.Check(s); err != nil {
			t.Errorf("unexpected rejection: %q", s)
		}
	}
	for _, s := range []string{`{}`, `{"version":"x","profanity":[],"explicit":[]}`, `null`, `{"version":"x","profanity":["!"],"explicit":["a"]}`} {
		if _, err := New([]byte(s)); err == nil {
			t.Error("invalid dictionary accepted")
		}
	}
}

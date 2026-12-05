package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPushValidationAndRedirect(t *testing.T) {
	priv, pub, _ := webpush.GenerateVAPIDKeys()
	cfg := Config{PublicKey: pub, PrivateKey: priv, Subject: "mailto:test@example.test"}
	s, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	in := domain.SubscriptionInput{}
	in.Keys.P256DH = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	in.Keys.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	for _, endpoint := range []string{"http://example.com/push", "https://localhost/push", "https://127.0.0.1/push", "https://169.254.169.254/latest/meta-data/", "https://100.100.100.200/", "https://[::1]/", "https://[::ffff:127.0.0.1]/", "https://user:password@example.com/push", "https://example.com:8443/push", "https://[64:ff9b::7f00:1]/"} {
		in.Endpoint = endpoint
		if s.Validate(in) == nil {
			t.Errorf("accepted unsafe endpoint %s", endpoint)
		}
	}
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer source.Close()
	cfg.TestMode = true
	cfg.TestEndpoint = source.URL
	s, e = New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	in.Endpoint = source.URL
	if e = s.Validate(in); e != nil {
		t.Fatal(e)
	}
	status, e := s.Send(context.Background(), domain.Subscription{Endpoint: in.Endpoint, P256DH: in.Keys.P256DH, Auth: in.Keys.Auth}, []byte(`{"event_id":"test"}`))
	if e != nil || status != 302 || reached {
		t.Fatalf("redirect followed: status %d err %v reached %v", status, e, reached)
	}
	cfg.TestMode = false
	if _, e = New(cfg); e == nil {
		t.Fatal("test exception permitted outside test config")
	}
	cfg.TestEndpoint = ""
	cfg.PrivateKey = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, e = New(cfg); e == nil {
		t.Fatal("invalid private scalar accepted")
	}
}

// Package push implements encrypted Web Push with DNS-pinned public-only egress.
package push

import (
	"bytes"
	"context"
	"crypto/ecdh"

	"encoding/base64"
	"errors"
	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/kungrem23/pulse-backend/internal/domain"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type Config struct {
	PublicKey, PrivateKey, Subject string
	TestEndpoint                   string
	TestMode                       bool
}
type Sender struct {
	config Config
	client *http.Client
}

func New(c Config) (*Sender, error) {
	pub, e := base64.RawURLEncoding.DecodeString(c.PublicKey)
	if e != nil {
		return nil, errors.New("invalid VAPID public key")
	}
	priv, e := base64.RawURLEncoding.DecodeString(c.PrivateKey)
	if e != nil || len(priv) != 32 {
		return nil, errors.New("invalid VAPID private key")
	}
	private, e := ecdh.P256().NewPrivateKey(priv)
	if e != nil {
		return nil, errors.New("invalid VAPID scalar")
	}
	if !bytes.Equal(pub, private.PublicKey().Bytes()) {
		return nil, errors.New("VAPID key pair mismatch")
	}
	u, e := url.Parse(c.Subject)
	if e != nil || !((u.Scheme == "mailto" && u.Opaque != "") || (u.Scheme == "https" && u.Host != "")) {
		return nil, errors.New("VAPID subject must be mailto or HTTPS")
	}
	if c.TestEndpoint != "" && !c.TestMode {
		return nil, errors.New("test push endpoint requires test mode")
	}
	s := &Sender{config: c}
	tr := &http.Transport{Proxy: nil, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second, MaxResponseHeaderBytes: 16 << 10}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if e != nil || len(ips) == 0 {
			return nil, errors.New("push DNS failed")
		}
		test := false
		if c.TestMode && c.TestEndpoint != "" {
			u, _ := url.Parse(c.TestEndpoint)
			test = u.Host == address
		}
		for _, ip := range ips {
			if !publicIP(ip) && !test {
				return nil, errors.New("non-public push destination")
			}
		}
		var last error
		for _, ip := range ips {
			d := net.Dialer{Timeout: 5 * time.Second}
			conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return conn, nil
			}
			last = e
		}
		return nil, last
	}
	s.client = &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s, nil
}
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, cidr := range []string{"100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "2001:db8::/32", "2001::/32", "2002::/16"} {
		if netip.MustParsePrefix(cidr).Contains(ip) {
			return false
		}
	}
	return true
}
func (s *Sender) Validate(c domain.SubscriptionInput) error {
	u, e := url.Parse(c.Endpoint)
	if e != nil || len(c.Endpoint) > 4096 || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(u.Hostname(), "%") {
		return errors.New("invalid push endpoint")
	}
	test := s.config.TestMode && c.Endpoint == s.config.TestEndpoint
	if !test && (u.Scheme != "https" || (u.Port() != "" && u.Port() != "443")) {
		return errors.New("push requires HTTPS")
	}
	if test && u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("invalid test endpoint")
	}
	if ip, e := netip.ParseAddr(u.Hostname()); e == nil && !publicIP(ip) && !test {
		return errors.New("non-public push endpoint")
	}
	if !test {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
		if err != nil || len(ips) == 0 {
			return errors.New("invalid push DNS")
		}
		for _, ip := range ips {
			if !publicIP(ip) {
				return errors.New("non-public push DNS")
			}
		}
	}
	key, e := base64.RawURLEncoding.DecodeString(c.Keys.P256DH)
	if e != nil {
		return errors.New("invalid push key")
	}
	if _, e = ecdh.P256().NewPublicKey(key); e != nil {
		return errors.New("invalid push curve key")
	}
	auth, e := base64.RawURLEncoding.DecodeString(c.Keys.Auth)
	if e != nil || len(auth) != 16 {
		return errors.New("invalid auth key")
	}
	return nil
}
func (s *Sender) PublicKey() string { return s.config.PublicKey }
func (s *Sender) Send(ctx context.Context, c domain.Subscription, data []byte) (int, error) {
	in := domain.SubscriptionInput{Endpoint: c.Endpoint}
	in.Keys.P256DH = c.P256DH
	in.Keys.Auth = c.Auth
	if e := s.Validate(in); e != nil {
		return 0, e
	}
	resp, e := webpush.SendNotificationWithContext(ctx, data, &webpush.Subscription{Endpoint: c.Endpoint, Keys: webpush.Keys{P256dh: c.P256DH, Auth: c.Auth}}, &webpush.Options{HTTPClient: s.client, Subscriber: s.config.Subject, VAPIDPublicKey: s.config.PublicKey, VAPIDPrivateKey: s.config.PrivateKey, TTL: 3600})
	if e != nil {
		return 0, errors.New("push request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

//go:build linux && !android

package netproxy

import (
	"net/url"
	"testing"
)

func TestLinuxSystemProxiesFrom(t *testing.T) {
	t.Parallel()
	s := linuxSystemProxiesFrom(func(u *url.URL) *url.URL {
		switch u.Scheme {
		case "http":
			p, _ := url.Parse("http://127.0.0.1:7890")
			return p
		case "https":
			p, _ := url.Parse("socks5://127.0.0.1:7891")
			return p
		default:
			return nil
		}
	})
	if s.http == nil || s.http.String() != "http://127.0.0.1:7890" {
		t.Fatalf("http proxy = %v, want http://127.0.0.1:7890", s.http)
	}
	if s.https != nil {
		t.Fatalf("https proxy = %v, want nil (socks routed to socks field)", s.https)
	}
	if s.socks == nil || s.socks.String() != "socks5://127.0.0.1:7891" {
		t.Fatalf("socks proxy = %v, want socks5://127.0.0.1:7891", s.socks)
	}
	if got := s.pick("https"); got == nil || got.String() != "socks5://127.0.0.1:7891" {
		t.Fatalf("pick(https) = %v, want socks5://127.0.0.1:7891", got)
	}

	empty := linuxSystemProxiesFrom(func(*url.URL) *url.URL { return nil })
	if empty.pick("http") != nil || empty.pick("https") != nil {
		t.Fatalf("expected nil proxies for direct, got %+v", empty)
	}
}

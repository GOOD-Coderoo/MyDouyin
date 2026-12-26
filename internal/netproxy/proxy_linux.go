//go:build linux && !android

package netproxy

import (
	"net/url"
	"strings"

	mygonetproxy "github.com/egoist/mygo/netproxy"
)

func readSystemProxies() systemProxies {
	return linuxSystemProxiesFrom(mygonetproxy.System)
}

func linuxSystemProxiesFrom(lookup func(*url.URL) *url.URL) systemProxies {
	if lookup == nil {
		return systemProxies{}
	}
	var s systemProxies
	for _, target := range []struct {
		scheme string
		rawURL string
	}{
		{"http", "http://example.com"},
		{"https", "https://example.com"},
	} {
		tu, err := url.Parse(target.rawURL)
		if err != nil {
			continue
		}
		pu := lookup(tu)
		if pu == nil {
			continue
		}
		switch strings.ToLower(pu.Scheme) {
		case "socks", "socks5", "socks5h":
			if s.socks == nil {
				s.socks = pu
			}
		case "http", "https":
			if target.scheme == "http" && s.http == nil {
				s.http = pu
			} else if target.scheme == "https" && s.https == nil {
				s.https = pu
			}
		}
	}
	return s
}

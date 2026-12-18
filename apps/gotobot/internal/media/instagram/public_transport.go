package instagram

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var blockedPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func approvedPublicHost(host string) bool {
	host = strings.ToLower(host)
	switch host {
	case "instagram.com", "www.instagram.com", "m.instagram.com", "instavideodl.com", "www.instavideodl.com", "saveclip.app", "v3.saveclip.app", "snapinsta.com.br", "base44.app", "indown.io":
		return true
	}
	for _, base := range []string{"cdninstagram.com", "fbcdn.net", "snapcdn.app"} {
		if host == base || strings.HasSuffix(host, "."+base) {
			return true
		}
	}
	return false
}

func approvedPublicURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && u.Opaque == "" && (u.Port() == "" || u.Port() == "443") && approvedPublicHost(u.Hostname())
}

func publicDestinationIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range blockedPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func validatePublicRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 || !approvedPublicURL(req.URL) {
		return errors.New("Instagram redirect is not approved")
	}
	if len(via) > 0 && req.URL.Hostname() != via[len(via)-1].URL.Hostname() {
		req.Header.Del("Cookie")
		req.Header.Del("Authorization")
		req.Header.Del("Referer")
		req.Header.Del("Origin")
		req.Header.Del("X-CSRF-Token")
	}
	return nil
}

func publicTransport() *http.Transport {
	return &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: 15 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			h, p, err := net.SplitHostPort(address)
			if err != nil || p != "443" || !approvedPublicHost(h) {
				return nil, errors.New("Instagram connection destination is not approved")
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("Instagram resolver could not reach approved host")
			}
			for _, ip := range ips {
				if !publicDestinationIP(ip) {
					return nil, errors.New("Instagram resolved address is not public")
				}
			}
			d := net.Dialer{Timeout: 5 * time.Second}
			for _, ip := range ips {
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), p))
				if err == nil {
					return conn, nil
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("Instagram connection to approved host failed")
		}}
}

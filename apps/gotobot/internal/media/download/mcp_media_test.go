package download

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

type testMediaTransport func(*http.Request) (*http.Response, error)

func (f testMediaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPMediaNetworkGate(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "192.0.2.1", "::1", "fc00::1", "::ffff:127.0.0.1", "2001:db8::1", "2002::1", "64:ff9b::1"} {
		if mcpPublicIP(netip.MustParseAddr(ip)) {
			t.Fatalf("accepted reserved address %s", ip)
		}
	}
	for _, ips := range [][]netip.Addr{{netip.MustParseAddr("127.0.0.1")}, {netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("169.254.169.254")}} {
		calls := 0
		_, err := mcpDial(context.Background(), "tcp", "v.tiktokcdn.com:443", func(context.Context, string, string) ([]netip.Addr, error) { return ips, nil }, func(context.Context, string, string) (net.Conn, error) { calls++; return nil, nil })
		if err == nil || calls != 0 {
			t.Fatal("private/mixed DNS reached dial")
		}
	}
	lookups := 0
	sentinel := errors.New("offline dial sentinel")
	_, err := mcpDial(context.Background(), "tcp", "v.tiktokcdn.com:443", func(context.Context, string, string) ([]netip.Addr, error) {
		lookups++
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "8.8.8.8:443" {
			t.Fatal(addr)
		}
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) || lookups != 1 {
		t.Fatal("DNS not pinned", err, lookups)
	}
}
func TestMCPMediaTransportRejectsRedirectsAndHostConfusion(t *testing.T) {
	calls := 0
	client := mcpHTTPClient()
	client.Transport = mcpMediaTransport{testMediaTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://127.0.0.1/secret"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	for _, url := range []string{"http://v.tiktokcdn.com/x", "https://v.tiktokcdn.com.evil.test/x", "https://evil.test/x", "https://127.0.0.1/x", "https://v.tiktokcdn.com:444/x", "https://user@v.tiktokcdn.com/x", "https://tikdownloader.io/admin"} {
		if r, e := client.Get(url); e == nil {
			r.Body.Close()
			t.Fatalf("accepted %s", url)
		}
	}
	if calls != 0 {
		t.Fatal("disallowed requests reached transport")
	}
	r, e := client.Get("https://v.tiktokcdn.com/video")
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 302 || calls != 1 {
		t.Fatal("unexpected redirect traversal")
	}
}

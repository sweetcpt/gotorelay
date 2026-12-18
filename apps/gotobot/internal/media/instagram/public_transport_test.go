package instagram

import (
	"net/http"
	"net/netip"
	"net/url"
	"testing"
)

func TestPublicDestinationPolicy(t *testing.T) {
	for _, c := range []struct {
		url  string
		want bool
	}{
		{"https://www.instagram.com/p/ABC/", true}, {"https://media.cdninstagram.com/image", true},
		{"https://unapproved.example/image", false}, {"http://www.instagram.com/", false},
		{"https://www.instagram.com:8443/", false},
	} {
		u, err := url.Parse(c.url)
		if err != nil || approvedPublicURL(u) != c.want {
			t.Fatalf("unexpected policy for %q", c.url)
		}
	}
	for _, c := range []struct {
		ip   string
		want bool
	}{{"192.0.2.1", false}, {"::1", false}, {"10.0.0.1", false}, {"100.64.0.1", false}, {"2606:4700:4700::1111", true}} {
		if publicDestinationIP(netip.MustParseAddr(c.ip)) != c.want {
			t.Fatalf("unexpected IP category for %s", c.ip)
		}
	}
	orig, _ := http.NewRequest("GET", "https://instavideodl.com/public", nil)
	next, _ := http.NewRequest("GET", "https://media.cdninstagram.com/public", nil)
	next.Header.Set("Authorization", "fixture")
	if err := validatePublicRedirect(next, []*http.Request{orig}); err != nil || next.Header.Get("Authorization") != "" {
		t.Fatal("cross-destination redirect must drop credentials")
	}
}

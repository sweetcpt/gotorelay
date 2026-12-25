package socialfeed

import (
	"errors"
	"strings"
	"testing"
)

// TestCookieFailureSafeDetailRedacts ensures the durable discovery-failure
// summary keeps observable classification (stage/kind/status) while stripping
// credentials, absolute paths and signed-URL secrets.
func TestCookieFailureSafeDetailRedacts(t *testing.T) {
	raw := "gallery-dl failed: token=SUPERSECRET cookie=sessionid=abc " +
		"/fixture/adapter/private/cookies.txt https://x.example/a?sig=zzz HTTP 429"
	err := newCookieFailure(raw)
	var f *cookieFailure
	if !errors.As(err, &f) {
		t.Fatal("expected *cookieFailure")
	}
	detail := f.SafeDetail()
	for _, leak := range []string{"SUPERSECRET", "sessionid=abc", "/fixture/adapter", "sig=zzz", "x.example"} {
		if strings.Contains(detail, leak) {
			t.Fatalf("detail leaked %q: %s", leak, detail)
		}
	}
	if !strings.HasPrefix(detail, "stage=discovery") {
		t.Fatalf("detail missing stage: %s", detail)
	}
	if !strings.Contains(detail, "status=429") {
		t.Fatalf("detail missing status: %s", detail)
	}
	// DiscoveryFailureDetail surfaces the same sanitized summary for callers.
	if got := DiscoveryFailureDetail(err); got != detail {
		t.Fatalf("DiscoveryFailureDetail mismatch: %q vs %q", got, detail)
	}
}

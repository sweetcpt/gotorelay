package instagram

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSnapinstaStoryFallback(t *testing.T) {
	pk := fmt.Sprint((nowFunc().UnixMilli() - igSnowflakeEpochMS) << 23)
	valid := fmt.Sprintf(`{"status":true,"media":[{"url":"https://example.test/p.jpg?ig_cache_key=%s"}]}`, base64.RawURLEncoding.EncodeToString([]byte(pk)))
	for _, first := range []string{`{"status":true,"media":[]}`, `{"status":true,"media":[{"url":"https://example.test/no-id"}]}`, valid} {
		calls := 0
		res := new(storyCooldowns).resolve(t.Context(), "https://www.instagram.com/stories/demo/", "", func(_ *http.Client, req *http.Request) (*http.Response, error) {
			calls++
			body := valid
			if calls == 1 {
				body = first
			} else if req.URL.Host != "base44.app" {
				t.Fatal("wrong fallback")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		want := 2
		if first == valid {
			want = 1
		}
		if calls != want || res.Status != "ok" || len(res.Items) != 1 || res.Items[0].MediaPK != pk {
			t.Errorf("calls=%d status=%s", calls, res.Status)
		}
	}
}

func TestSnapinstaUnverifiedEmptyStillFails(t *testing.T) {
	calls := 0
	res := new(storyCooldowns).resolve(t.Context(), "https://www.instagram.com/stories/demo/", "", func(_ *http.Client, _ *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":true,"media":[]}`))}, nil
	})
	if calls != 2 || res.Status != "error" || res.VerifiedEmpty {
		t.Fatalf("calls=%d result=%+v", calls, res)
	}
}

func TestStoryRateLimitSharedAcrossAccounts(t *testing.T) {
	var limits storyCooldowns
	hits := map[string]int{}
	do := func(_ *http.Client, req *http.Request) (*http.Response, error) {
		hits[req.URL.Host]++
		code := 200
		if req.URL.Host == "snapinsta.com.br" {
			code = 429
		}
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"3600"}}, Body: io.NopCloser(strings.NewReader(`{"status":false}`))}, nil
	}
	for _, name := range []string{"demo", "another"} {
		got := limits.resolve(t.Context(), "https://www.instagram.com/stories/"+name+"/", "", do)
		if got.Status != "rate_limited" {
			t.Fatalf("unexpected outcome %s", got.Status)
		}
	}
	if hits["snapinsta.com.br"] != 1 || hits["base44.app"] != 2 {
		t.Fatal(hits)
	}
	if limits.blocked("https://snapinsta.com.br/api/download.php", time.Now().Add(61*time.Minute)) {
		t.Fatal("cooldown did not expire")
	}
	if !limits.blocked("https://snapinsta.com.br/api/download.php", time.Now().Add(45*time.Minute)) {
		t.Fatal("Retry-After lost")
	}
}

func TestStoryDailyRateLimitCooldown(t *testing.T) {
	var limits storyCooldowns
	pk := fmt.Sprint((nowFunc().UnixMilli() - igSnowflakeEpochMS) << 23)
	valid := fmt.Sprintf(`{"status":true,"media":[{"url":"https://example.test/p.jpg?ig_cache_key=%s"}]}`, base64.RawURLEncoding.EncodeToString([]byte(pk)))
	hits := map[string]int{}
	do := func(_ *http.Client, req *http.Request) (*http.Response, error) {
		hits[req.URL.Host]++
		if req.URL.Host == "snapinsta.com.br" {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status":false,"message":"Você atingiu o limite de downloads por hoje. Volte amanhã!"}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(valid)),
		}, nil
	}
	got := limits.resolve(t.Context(), "https://www.instagram.com/stories/demo/", "", do)
	if got.Status != "ok" || len(got.Items) != 1 || got.Items[0].MediaPK != pk {
		t.Fatalf("fallback failed: %+v", got)
	}
	if !limits.blocked("https://snapinsta.com.br/api/download.php", time.Now().Add(5*time.Hour)) {
		t.Fatal("daily limit cooldown shorter than 6h")
	}
	if limits.blocked("https://snapinsta.com.br/api/download.php", time.Now().Add(6*time.Hour+time.Minute)) {
		t.Fatal("daily limit cooldown did not expire")
	}
}

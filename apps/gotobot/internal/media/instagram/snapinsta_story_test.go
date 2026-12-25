package instagram

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSnapinstaStoryFallback(t *testing.T) {
	pk := fmt.Sprint((nowFunc().UnixMilli() - igSnowflakeEpochMS) << 23)
	valid := fmt.Sprintf(`{"status":true,"media":[{"url":"https://example.test/p.jpg?ig_cache_key=%s"}]}`, base64.RawURLEncoding.EncodeToString([]byte(pk)))
	for _, first := range []string{`{"status":true,"media":[]}`, `{"status":true,"media":[{"url":"https://example.test/no-id"}]}`, valid} {
		calls := 0
		res := resolveSnapinstaWith(t.Context(), "https://www.instagram.com/stories/demo/", "", func(_ *http.Client, req *http.Request) (*http.Response, error) {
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
	res := resolveSnapinstaWith(t.Context(), "https://www.instagram.com/stories/demo/", "", func(_ *http.Client, _ *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":true,"media":[]}`))}, nil
	})
	if calls != 2 || res.Status != "error" || res.VerifiedEmpty {
		t.Fatalf("calls=%d result=%+v", calls, res)
	}
}

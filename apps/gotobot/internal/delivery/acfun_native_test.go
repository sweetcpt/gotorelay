package delivery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestNativeAcfunUploaderStreamsFourMiBFragmentsAndReturnsReceipt(t *testing.T) {
	var mu sync.Mutex
	fragmentSizes := map[string][]int{}
	fragmentIDs := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video/api/getKSCloudToken":
			requireAcfunCookie(t, r)
			_ = r.ParseForm()
			if r.Form.Get("fileName") != "video.mp4" || r.Form.Get("template") != "1" {
				t.Fatalf("token form = %v", r.Form)
			}
			writeJSON(t, w, map[string]any{"taskId": "123", "token": "video-token", "uploadConfig": map[string]any{"partSize": 4 << 20}})
		case "/api/upload/fragment":
			if got := r.Header.Get("Cookie"); got != "" {
				t.Fatalf("upload host received member cookie: %q", got)
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			token := r.URL.Query().Get("upload_token")
			mu.Lock()
			fragmentSizes[token] = append(fragmentSizes[token], len(body))
			fragmentIDs[token] = append(fragmentIDs[token], r.URL.Query().Get("fragment_id"))
			mu.Unlock()
			writeJSON(t, w, map[string]any{"result": 1})
		case "/api/upload/complete":
			if got := r.Header.Get("Cookie"); got != "" {
				t.Fatalf("complete host received member cookie: %q", got)
			}
			writeJSON(t, w, map[string]any{"result": 1})
		case "/video/api/createVideo":
			requireAcfunCookie(t, r)
			_ = r.ParseForm()
			if r.Form.Get("videoKey") != "123" || r.Form.Get("fileName") != "video.mp4" || r.Form.Get("vodType") != "ksCloud" {
				t.Fatalf("createVideo form = %v", r.Form)
			}
			writeJSON(t, w, map[string]any{"result": 0, "videoId": 456})
		case "/video/api/uploadFinish":
			requireAcfunCookie(t, r)
			_ = r.ParseForm()
			if r.Form.Get("taskId") != "123" {
				t.Fatalf("uploadFinish task = %q", r.Form.Get("taskId"))
			}
			writeJSON(t, w, map[string]any{"result": 0})
		case "/common/api/getQiniuToken":
			requireAcfunCookie(t, r)
			writeJSON(t, w, map[string]any{"info": map[string]any{"token": "cover-token"}})
		case "/common/api/getUrlAfterUpload":
			requireAcfunCookie(t, r)
			_ = r.ParseForm()
			if r.Form.Get("bizFlag") != "web-douga-cover" || r.Form.Get("token") != "cover-token" {
				t.Fatalf("cover URL form = %v", r.Form)
			}
			writeJSON(t, w, map[string]any{"url": "https://cover.test/fixture.jpg"})
		case "/video/api/createDouga":
			requireAcfunCookie(t, r)
			_ = r.ParseForm()
			if r.Form.Get("channelId") != "110" || r.Form.Get("creationType") != "1" || r.Form.Get("originalLinkUrl") != "https://source.test/video" || r.Form.Get("originalDeclare") != "0" {
				t.Fatalf("createDouga form = %v", r.Form)
			}
			var videos []map[string]any
			if err := json.Unmarshal([]byte(r.Form.Get("videoInfos")), &videos); err != nil || len(videos) != 1 || videos[0]["videoId"] != float64(456) {
				t.Fatalf("videoInfos = %q err=%v", r.Form.Get("videoInfos"), err)
			}
			var tags []string
			if err := json.Unmarshal([]byte(r.Form.Get("tagNames")), &tags); err != nil || len(tags) != 6 {
				t.Fatalf("tagNames = %q err=%v", r.Form.Get("tagNames"), err)
			}
			writeJSON(t, w, map[string]any{"result": 0, "dougaId": "789"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	writeAcfunCookieFixture(t, filepath.Join(dir, "main.json"))
	video := filepath.Join(dir, "video.mp4")
	cover := filepath.Join(dir, "cover.jpg")
	if err := os.WriteFile(video, make([]byte, (4<<20)+17), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cover, make([]byte, (4<<20)+7), 0o600); err != nil {
		t.Fatal(err)
	}
	u := NewNativeAcfunUploader(dir, 110, 5*time.Second)
	u.HTTPClient = server.Client()
	u.endpoints = acfunTestEndpoints(server.URL)
	result, err := u.Upload(context.Background(), Request{
		Platform: tasks.PlatformAcfun, AccountID: "main", Files: []string{video}, CoverPath: cover,
		Title: strings.Repeat("题", 60), Description: strings.Repeat("简", 1200),
		Tags: []string{"1", "2", "3", "4", "5", "6", "7"}, SourceURL: "https://source.test/video",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExternalID != "AC789" || result.ExternalURL != "https://www.acfun.cn/v/ac789" || result.ReceiptVerifiedAt.IsZero() {
		t.Fatalf("receipt = %#v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(fragmentSizes["video-token"], []int{4 << 20, 17}) || !reflect.DeepEqual(fragmentIDs["video-token"], []string{"0", "1"}) {
		t.Fatalf("video fragments sizes=%v ids=%v", fragmentSizes["video-token"], fragmentIDs["video-token"])
	}
	if !reflect.DeepEqual(fragmentSizes["cover-token"], []int{4 << 20, 7}) || !reflect.DeepEqual(fragmentIDs["cover-token"], []string{"0", "1"}) {
		t.Fatalf("cover fragments sizes=%v ids=%v", fragmentSizes["cover-token"], fragmentIDs["cover-token"])
	}
}

func TestNativeAcfunUploaderRejectsUnexpectedServerPartSizeBeforeUpload(t *testing.T) {
	var fragmentCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video/api/getKSCloudToken":
			writeJSON(t, w, map[string]any{"taskId": "123", "token": "video-token", "uploadConfig": map[string]any{"partSize": 8 << 20}})
		case "/api/upload/fragment":
			fragmentCalls.Add(1)
			writeJSON(t, w, map[string]any{"result": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	writeAcfunCookieFixture(t, filepath.Join(dir, "main.json"))
	video := filepath.Join(dir, "video.mp4")
	cover := filepath.Join(dir, "cover.jpg")
	_ = os.WriteFile(video, []byte("video"), 0o600)
	_ = os.WriteFile(cover, []byte("cover"), 0o600)
	u := NewNativeAcfunUploader(dir, 110, time.Second)
	u.HTTPClient = server.Client()
	u.endpoints = acfunTestEndpoints(server.URL)
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformAcfun, AccountID: "main", Files: []string{video}, CoverPath: cover, Title: "title"})
	if err == nil || IsUncertain(err) || !strings.Contains(strings.ToLower(err.Error()), "part size") {
		t.Fatalf("unexpected part-size error = %v", err)
	}
	if fragmentCalls.Load() != 0 {
		t.Fatalf("fragment calls = %d, want 0", fragmentCalls.Load())
	}
}

func TestNativeAcfunUploaderRejectsUnsupportedCoverBeforeRemoteUpload(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeAcfunCookieFixture(t, filepath.Join(dir, "main.json"))
	video := filepath.Join(dir, "video.mp4")
	cover := filepath.Join(dir, "cover.gif")
	_ = os.WriteFile(video, []byte("video"), 0o600)
	_ = os.WriteFile(cover, []byte("gif"), 0o600)
	u := NewNativeAcfunUploader(dir, 110, time.Second)
	u.HTTPClient = server.Client()
	u.endpoints = acfunTestEndpoints(server.URL)
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformAcfun, AccountID: "main", Files: []string{video}, CoverPath: cover, Title: "title"})
	if err == nil || IsUncertain(err) || !strings.Contains(strings.ToLower(err.Error()), "cover format") {
		t.Fatalf("unsupported cover error = %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("remote calls = %d, want 0", calls.Load())
	}
}

func TestNativeAcfunUploaderTransportTimeoutAfterFirstFragmentIsUncertain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video/api/getKSCloudToken":
			writeJSON(t, w, map[string]any{"taskId": "123", "token": "video-token", "uploadConfig": map[string]any{"partSize": 4 << 20}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	writeAcfunCookieFixture(t, filepath.Join(dir, "main.json"))
	video := filepath.Join(dir, "video.mp4")
	cover := filepath.Join(dir, "cover.jpg")
	_ = os.WriteFile(video, []byte("video"), 0o600)
	_ = os.WriteFile(cover, []byte("cover"), 0o600)
	u := NewNativeAcfunUploader(dir, 110, 50*time.Millisecond)
	baseTransport := server.Client().Transport
	u.HTTPClient = &http.Client{Transport: acfunRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/upload/fragment" {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return baseTransport.RoundTrip(r)
	})}
	u.endpoints = acfunTestEndpoints(server.URL)
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformAcfun, AccountID: "main", Files: []string{video}, CoverPath: cover, Title: "title"})
	if err == nil || !IsUncertain(err) {
		t.Fatalf("fragment timeout = %v, want uncertain", err)
	}
}

func TestNativeAcfunUploaderTokenTimeoutIsUncertain(t *testing.T) {
	dir := t.TempDir()
	writeAcfunCookieFixture(t, filepath.Join(dir, "main.json"))
	video, cover := filepath.Join(dir, "video.mp4"), filepath.Join(dir, "cover.jpg")
	for _, path := range []string{video, cover} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u := NewNativeAcfunUploader(dir, 110, 20*time.Millisecond)
	u.HTTPClient = &http.Client{Transport: acfunRoundTripper(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformAcfun, AccountID: "main", Files: []string{video}, CoverPath: cover})
	if !IsUncertain(err) {
		t.Fatalf("token timeout = %v, want uncertain", err)
	}
}

func TestNativeAcfunUploaderNeverFollowsCredentialRedirect(t *testing.T) {
	var redirected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		http.Error(w, "unexpected redirect", http.StatusBadRequest)
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	u := NewNativeAcfunUploader("", 110, time.Second)
	u.HTTPClient = server.Client()
	var out any
	if err := u.postForm(context.Background(), server.URL, "sid=fixture", nil, &out); err == nil {
		t.Fatal("redirect accepted")
	}
	if redirected.Load() != 0 {
		t.Fatal("credential request redirected")
	}
}

func acfunTestEndpoints(base string) acfunEndpoints {
	return acfunEndpoints{
		token:       base + "/video/api/getKSCloudToken",
		fragment:    base + "/api/upload/fragment",
		complete:    base + "/api/upload/complete",
		finish:      base + "/video/api/uploadFinish",
		createVideo: base + "/video/api/createVideo",
		qiniu:       base + "/common/api/getQiniuToken",
		coverURL:    base + "/common/api/getUrlAfterUpload",
		createDouga: base + "/video/api/createDouga",
	}
}

func writeAcfunCookieFixture(t *testing.T, path string) {
	t.Helper()
	raw := []byte(`[{"name":"sid","value":"fixture-secret","domain":".member.acfun.cn","path":"/","secure":true}]`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireAcfunCookie(t *testing.T, r *http.Request) {
	t.Helper()
	if got := r.Header.Get("Cookie"); got != "sid=fixture-secret" {
		t.Fatalf("member cookie = %q", got)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, payload any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Fatal(err)
	}
}

type acfunRoundTripper func(*http.Request) (*http.Response, error)

func (f acfunRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

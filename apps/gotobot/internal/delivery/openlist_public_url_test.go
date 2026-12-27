package delivery

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

// TestOpenListPublicLinksFromSign proves that the public_base_url entry and
// the signed /d/ deep link are derived from the /api/fs/get signature, while
// the loopback BaseURL remains the API call target.
func TestOpenListPublicLinksFromSign(t *testing.T) {
	const publicBase = "https://play.example.com"
	const sign = "sig+n=/value"
	remote := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/fs/mkdir":
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			data, ok := remote[req.Path]
			if !ok {
				w.Write([]byte(`{"code":404,"message":"object not found"}`))
				return
			}
			sum := md5.Sum(data)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{
				"name": filepath.Base(req.Path), "path": req.Path, "size": len(data), "sign": sign,
				"hash_info": map[string]string{"md5": hex.EncodeToString(sum[:])},
			}})
		case "/api/fs/put":
			p, _ := url.PathUnescape(r.Header.Get("File-Path"))
			data, _ := io.ReadAll(r.Body)
			remote[p] = data
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/list":
			var entries []map[string]any
			for p, data := range remote {
				entries = append(entries, map[string]any{"name": filepath.Base(p), "size": len(data)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{"content": entries}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	media := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(media, []byte("media payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{
		ID: "gdrive", BaseURL: server.URL, PublicBaseURL: publicBase,
		MountPath: "/", Token: "test-token", VerifyMode: "hash",
	})
	result, err := u.Upload(context.Background(), Request{
		Platform: tasks.PlatformOpenList, AccountID: "gdrive", Files: []string{media}, RemoteDir: "Archive",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWeb := publicBase + "/Archive/clip.mp4"
	if result.OpenListWebURL != wantWeb {
		t.Fatalf("web entry = %q, want %q", result.OpenListWebURL, wantWeb)
	}
	if len(result.OpenListFiles) != 1 {
		t.Fatalf("file links = %#v", result.OpenListFiles)
	}
	wantDirect := publicBase + "/d/Archive/clip.mp4?sign=" + url.QueryEscape(sign)
	if result.OpenListFiles[0].DirectURL != wantDirect {
		t.Fatalf("direct link = %q, want %q", result.OpenListFiles[0].DirectURL, wantDirect)
	}
	// The original loopback API receipt is unchanged.
	if result.ExternalURL != server.URL+"/Archive/clip.mp4" {
		t.Fatalf("loopback external url changed: %q", result.ExternalURL)
	}
	if result.ReceiptVerifiedAt.IsZero() || !strings.HasPrefix(result.RemoteState, "verified:") {
		t.Fatalf("verification gate regressed: %#v", result)
	}
}

func TestOpenListPublicBaseURLFallback(t *testing.T) {
	target := OpenListTargetConfig{BaseURL: "https://api.example.com/"}
	if got := publicBaseURL(target); got != "https://api.example.com" {
		t.Fatalf("fallback = %q", got)
	}
	target.PublicBaseURL = "https://play.example.com/"
	if got := publicBaseURL(target); got != "https://play.example.com" {
		t.Fatalf("public base = %q", got)
	}
	if got := openListWebURL(OpenListTargetConfig{BaseURL: "https://api.example.com"}, "/Archive/a b.mp4"); got != "https://api.example.com/Archive/a%20b.mp4" {
		t.Fatalf("escaped web url = %q", got)
	}
}

func TestOpenListPlaybackTargetNoCrossRemoteFallback(t *testing.T) {
	gdriveOnly := NewOpenListUploader("", nil, OpenListTargetConfig{
		ID: "gdrive", BaseURL: "https://api.example.com", PublicBaseURL: "https://play.example.com",
		MountPath: "/GoogleDrive", Token: "test-token",
	})
	if _, ok := gdriveOnly.playbackTarget("teldrive:/NSFW/autovideo"); ok {
		t.Fatal("expected teldrive remote not to fall back to unrelated gdrive target")
	}
	if got, ok := gdriveOnly.playbackTarget("gdrive:/Archive"); !ok || got.ID != "gdrive" {
		t.Fatalf("expected explicit gdrive remote to match, got ok=%t id=%q", ok, got.ID)
	}
	withTGDrive := NewOpenListUploader("", nil,
		OpenListTargetConfig{ID: "gdrive", MountPath: "/GoogleDrive"},
		OpenListTargetConfig{ID: "openlist-tgdrive", MountPath: "/TelDrive"},
	)
	if got, ok := withTGDrive.playbackTarget("teldrive:/NSFW/autovideo"); !ok || got.ID != "openlist-tgdrive" {
		t.Fatalf("expected teldrive to match openlist-tgdrive, got ok=%t id=%q", ok, got.ID)
	}
}

func TestOpenListPublicBaseURLRejectsLoopback(t *testing.T) {
	for _, bad := range []string{"http://127.0.0.1:5244", "http://localhost:5244", "http://0.0.0.0:5244", "http://[::1]:5244", "http://sub.localhost:5244"} {
		target := OpenListTargetConfig{BaseURL: bad}
		if got := publicBaseURL(target); got != "" {
			t.Fatalf("expected empty for %q, got %q", bad, got)
		}
		if got := openListWebURL(target, "/a.mp4"); got != "" {
			t.Fatalf("expected empty web for %q, got %q", bad, got)
		}
		if got := openListDirectURL(target, "/a.mp4", "sig"); got != "" {
			t.Fatalf("expected empty direct for %q, got %q", bad, got)
		}
	}
	target := OpenListTargetConfig{BaseURL: "http://127.0.0.1:5244", PublicBaseURL: "https://alist.example.com/"}
	if got := openListWebURL(target, "/Archive/a b.mp4"); got != "https://alist.example.com/Archive/a%20b.mp4" {
		t.Fatalf("unexpected web url: %q", got)
	}
}

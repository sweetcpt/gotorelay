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
	"sync"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestOpenListLaterFileSuccessMakesEarlierFailureUncertain(t *testing.T) {
	remote := map[string][]byte{}
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			_, _ = io.WriteString(w, `{"code":200}`)
		case "/api/fs/get":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			data, ok := remote[req.Path]
			mu.Unlock()
			if !ok {
				_, _ = io.WriteString(w, `{"code":404,"message":"object not found"}`)
				return
			}
			sum := md5.Sum(data)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": filepath.Base(req.Path), "path": req.Path, "size": len(data), "hash_info": map[string]string{"md5": hex.EncodeToString(sum[:])}}})
		case "/api/fs/put":
			path, _ := url.PathUnescape(r.Header.Get("File-Path"))
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			remote[path] = data
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":200}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.mp4")
	valid := filepath.Join(dir, "valid.mp4")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valid, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", MaxConcurrency: 2})
	result, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{empty, valid}})
	mu.Lock()
	count := len(remote)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("uploaded file count=%d", count)
	}
	if !IsUncertain(err) {
		t.Fatalf("partial upload must be uncertain, got %v", err)
	}
	if len(result.RemotePaths) != 2 || result.RemotePaths[0] != "" || filepath.Base(result.RemotePaths[1]) != "valid.mp4" {
		t.Fatalf("partial upload lost reconcile paths: %#v", result.RemotePaths)
	}
}

func TestOpenListLaterUncertainFailureIsNotMasked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			_, _ = io.WriteString(w, `{"code":200}`)
		case "/api/fs/get":
			_, _ = io.WriteString(w, `{"code":404,"message":"object not found"}`)
		case "/api/fs/put":
			_, _ = io.Copy(io.Discard, r.Body)
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.mp4")
	valid := filepath.Join(dir, "valid.mp4")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valid, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", MaxConcurrency: 2})
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{empty, valid}})
	if !IsUncertain(err) {
		t.Fatalf("later uncertain error was masked: %v", err)
	}
}

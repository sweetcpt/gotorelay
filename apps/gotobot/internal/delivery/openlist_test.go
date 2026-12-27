package delivery

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestOpenListStreamsMultipleFilesAndVerifiesReceipts(t *testing.T) {
	remote := map[string][]byte{}
	var remoteMu sync.RWMutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/d/") && r.Header.Get("Authorization") != "test-token" {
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
			remoteMu.RLock()
			data, ok := remote[req.Path]
			remoteMu.RUnlock()
			if !ok {
				w.Write([]byte(`{"code":404,"message":"object not found"}`))
				return
			}
			sum := md5.Sum(data)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{
				"name": filepath.Base(req.Path), "path": req.Path, "size": len(data), "sign": "signed",
				"hash_info": map[string]string{"md5": hex.EncodeToString(sum[:])},
			}})
		case "/api/fs/put":
			p := r.Header.Get("File-Path")
			p, _ = url.PathUnescape(p)
			data, _ := io.ReadAll(r.Body)
			remoteMu.Lock()
			remote[p] = data
			remoteMu.Unlock()
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/list":
			var entries []map[string]any
			remoteMu.RLock()
			for p, data := range remote {
				entries = append(entries, map[string]any{"name": filepath.Base(p), "size": len(data)})
			}
			remoteMu.RUnlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{"content": entries}})
		case "/d/":
			http.Error(w, "missing path", http.StatusNotFound)
		default:
			if strings.HasPrefix(r.URL.Path, "/d/") {
				p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/d/"))
				remoteMu.RLock()
				data, ok := remote["/"+p]
				if !ok {
					data, ok = remote[p]
				}
				remoteMu.RUnlock()
				if !ok {
					http.NotFound(w, r)
					return
				}
				start, end := 0, len(data)-1
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				if end >= len(data) {
					end = len(data) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	files := []string{filepath.Join(dir, "one.mp4"), filepath.Join(dir, "two.mp4")}
	contents := [][]byte{[]byte("first media payload"), []byte("second media payload")}
	for i := range files {
		if err := os.WriteFile(files[i], contents[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", VerifyMode: "range"})
	result, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: files, RemoteDir: "2026/11"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExternalID == "" || result.ReceiptVerifiedAt.IsZero() || !strings.HasPrefix(result.RemoteState, "verified:") {
		t.Fatalf("incomplete receipt: %#v", result)
	}
	if len(remote) != 2 {
		t.Fatalf("expected two uploaded files, got %d", len(remote))
	}

	// Reconciliation accepts an exact existing object and refuses a same-size
	// collision whose sampled content differs; neither path overwrites it.
	_, err = u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: files[:1], RemoteDir: "2026/11"})
	if err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	remote["/archive/2026/11/one.mp4"] = []byte("changed media payload")
	_, err = u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: files[:1], RemoteDir: "2026/11"})
	if err == nil || !errors.Is(err, errOpenListConflict) {
		t.Fatalf("expected same-name collision, got %v", err)
	}
}

func TestOpenListFakeUploaderDistinguishesRangeAndWeakReceipts(t *testing.T) {
	remote := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			_, _ = w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			data, ok := remote[req.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":404,"message":"object not found"}`))
				return
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"code":200,"message":"success","data":{"name":%q,"path":%q,"size":%d,"sign":"signed"}}`, filepath.Base(req.Path), req.Path, len(data))))
		case "/api/fs/put":
			p, _ := url.PathUnescape(r.Header.Get("File-Path"))
			data, _ := io.ReadAll(r.Body)
			remote[p] = data
			_, _ = w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/list":
			entries := make([]map[string]any, 0, len(remote))
			for p, data := range remote {
				entries = append(entries, map[string]any{"name": filepath.Base(p), "size": len(data)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{"content": entries}})
		default:
			if !strings.HasPrefix(r.URL.Path, "/d/") {
				http.NotFound(w, r)
				return
			}
			p := strings.TrimPrefix(r.URL.Path, "/d")
			data := remote[p]
			start, end := 0, len(data)-1
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
			if end >= len(data) {
				end = len(data) - 1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[start : end+1])
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	upload := func(name, mode string) Result {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte(name), 700), 0o600); err != nil {
			t.Fatal(err)
		}
		u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", VerifyMode: mode})
		result, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{path}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	ranged := upload("range.mp4", "range")
	if ranged.RemoteState != "verified:range_sample" {
		t.Fatalf("range receipt = %q", ranged.RemoteState)
	}
	weak := upload("weak.mp4", "size")
	if weak.RemoteState != "verified:size_only" {
		t.Fatalf("weak receipt = %q", weak.RemoteState)
	}
	delivery := tasks.Delivery{Platform: tasks.PlatformOpenList, ExternalID: weak.ExternalID, RemoteState: weak.RemoteState, ReceiptVerifiedAt: weak.ReceiptVerifiedAt}
	if delivery.VerifiedOpenListReceipt() {
		t.Fatal("size-only receipt must not satisfy the cleanup receipt gate")
	}
}

// A matching size and a matching 1 KiB prefix are not proof of file identity.
// Without a driver hash the existing object must stay frozen, with no PUT.
func TestOpenListExistingFileWithoutDriverHashIsUncertainAndNeverOverwritten(t *testing.T) {
	local := bytes.Repeat([]byte("a"), 2048)
	remote := append(append([]byte(nil), local[:1024]...), bytes.Repeat([]byte("b"), 1024)...)
	puts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{
				"name": "clip.mp4", "path": "/archive/clip.mp4", "size": len(remote), "sign": "signed",
			}})
		case "/api/fs/put":
			puts++
			_, _ = io.Copy(io.Discard, r.Body)
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/d/archive/clip.mp4":
			_, _ = w.Write(local[:1024])
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, local, 0o600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", VerifyMode: "range"})
	_, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{path}})
	if !IsUncertain(err) {
		t.Fatalf("same size and prefix without hash must stay uncertain; got %v", err)
	}
	if puts != 0 {
		t.Fatalf("existing object must not be overwritten; puts=%d", puts)
	}
}

// The driver hash wins over a conflicting Range sample: content identity is
// decided by the full-content digest, not by a bounded byte prefix.
func TestOpenListDriverHashDecidesExistingFileIdentity(t *testing.T) {
	local := []byte("verified content payload")
	other := []byte("conflicting prefix payload")
	puts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			sum := md5.Sum(local)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{
				"name": "clip.mp4", "path": "/archive/clip.mp4", "size": len(local), "sign": "signed",
				"hashinfo": `{"MD5":"` + hex.EncodeToString(sum[:]) + `"}`,
			}})
		case "/api/fs/put":
			puts++
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/d/archive/clip.mp4":
			_, _ = w.Write(other)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, local, 0o600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, MountPath: "/archive", Token: "test-token", VerifyMode: "range"})
	result, err := u.Upload(context.Background(), Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{path}})
	if err != nil {
		t.Fatalf("hash match must be an idempotent success: %v", err)
	}
	if puts != 0 || result.RemoteState != "verified:hash" {
		t.Fatalf("puts=%d state=%q", puts, result.RemoteState)
	}
}

func TestOpenListReconcileFilesVerifiesEachFileAndPersistsPaths(t *testing.T) {
	dir := t.TempDir()
	localPaths := []string{filepath.Join(dir, "one.mp4"), filepath.Join(dir, "two.mp4")}
	contents := [][]byte{[]byte("first retained payload"), []byte("second retained payload")}
	remote := map[string][]byte{}
	for i, p := range localPaths {
		if err := os.WriteFile(p, contents[i], 0o600); err != nil {
			t.Fatal(err)
		}
		remote["/archive/retry/"+filepath.Base(p)] = contents[i]
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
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
			sum := sha256.Sum256(data)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{
				"name": filepath.Base(req.Path), "path": req.Path, "size": len(data),
				"hash_info": map[string]string{"sha256": hex.EncodeToString(sum[:])},
			}})
		case "/api/fs/put":
			t.Fatal("reconciliation must never upload")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, Token: "test-token"})
	pairs := []OpenListReconcileFile{
		{RemotePath: "/archive/retry/one.mp4", LocalPath: localPaths[0]},
		{RemotePath: "/archive/retry/two.mp4", LocalPath: localPaths[1]},
	}
	result, err := u.ReconcileOpenListFiles(context.Background(), "target", pairs)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.RemotePaths) != 2 || result.RemoteState != "verified:hash" {
		t.Fatalf("result = %#v", result)
	}
	tampered := append([]byte(nil), contents[1]...)
	tampered[0] = 'X'
	remote["/archive/retry/two.mp4"] = tampered
	if _, err := u.ReconcileOpenListFiles(context.Background(), "target", pairs); err == nil {
		t.Fatal("a tampered second file must block reconciliation")
	}
}

func TestOpenListInterruptedUploadIsUncertainAndNotRetriedInline(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fs/mkdir":
			w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			w.Write([]byte(`{"code":404,"message":"object not found"}`))
		case "/api/fs/put":
			close(started)
			_, _ = io.Copy(io.Discard, r.Body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	file := filepath.Join(t.TempDir(), "large.bin")
	if err := os.WriteFile(file, bytes.Repeat([]byte("x"), 2<<20), 0600); err != nil {
		t.Fatal(err)
	}
	u := NewOpenListUploader("", nil, OpenListTargetConfig{ID: "target", BaseURL: server.URL, Token: "test-token", UploadTimeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := u.Upload(ctx, Request{Platform: tasks.PlatformOpenList, AccountID: "target", Files: []string{file}})
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !IsUncertain(err) {
		t.Fatalf("interrupted upload must require reconciliation; got %v", err)
	}
}

func TestResolvePlaybackLinksRetryAndDiagnostics(t *testing.T) {
	t.Run("retries refresh once when object initially missing", func(t *testing.T) {
		listCalls := 0
		getCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/fs/list":
				listCalls++
				_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"content":[]}}`))
			case "/api/fs/get":
				getCalls++
				if getCalls == 1 {
					_, _ = w.Write([]byte(`{"code":404,"message":"object not found"}`))
					return
				}
				_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"name":"clip.mp4","path":"/archive/clip.mp4","size":10,"sign":"abc"}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		u := NewOpenListUploader("", nil, OpenListTargetConfig{
			ID:            "openlist-tgdrive",
			BaseURL:       srv.URL,
			PublicBaseURL: "https://play.example.com",
			MountPath:     "/archive",
			Token:         "test-token",
		})
		webURL, directURL, err := u.ResolvePlaybackLinks(context.Background(), "teldrive:", "clip.mp4")
		if err != nil {
			t.Fatalf("unexpected error after retry: %v", err)
		}
		if listCalls != 2 || getCalls != 2 {
			t.Fatalf("expected 2 list and 2 get calls, got list=%d get=%d", listCalls, getCalls)
		}
		if webURL != "https://play.example.com/archive/clip.mp4" || !strings.Contains(directURL, "sign=abc") {
			t.Fatalf("unexpected links: web=%q direct=%q", webURL, directURL)
		}
	})

	t.Run("classifies refresh vs missing_file vs missing_sign", func(t *testing.T) {
		cases := []struct {
			name      string
			listCode  int
			getBody   string
			wantStage string
		}{
			{
				name:      "refresh_failure_not_swallowed",
				listCode:  http.StatusBadGateway,
				getBody:   `{"code":404,"message":"object not found"}`,
				wantStage: "refresh",
			},
			{
				name:      "missing_file_after_refresh",
				listCode:  http.StatusOK,
				getBody:   `{"code":404,"message":"object not found"}`,
				wantStage: "missing_file",
			},
			{
				name:      "missing_sign",
				listCode:  http.StatusOK,
				getBody:   `{"code":200,"message":"success","data":{"name":"clip.mp4","path":"/archive/clip.mp4","size":10,"sign":""}}`,
				wantStage: "missing_sign",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/fs/list":
						w.WriteHeader(tc.listCode)
						if tc.listCode == http.StatusOK {
							_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"content":[]}}`))
						} else {
							_, _ = w.Write([]byte(`{"code":502,"message":"bad gateway"}`))
						}
					case "/api/fs/get":
						_, _ = w.Write([]byte(tc.getBody))
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				u := NewOpenListUploader("", nil, OpenListTargetConfig{
					ID:            "openlist-tgdrive",
					BaseURL:       srv.URL,
					PublicBaseURL: "https://play.example.com",
					MountPath:     "/archive",
					Token:         "test-token",
				})
				_, directURL, err := u.ResolvePlaybackLinks(context.Background(), "teldrive:", "clip.mp4")
				var pbErr *PlaybackLinkError
				if !errors.As(err, &pbErr) || pbErr.Stage != tc.wantStage {
					t.Fatalf("err = %v, want PlaybackLinkError stage %q", err, tc.wantStage)
				}
				if directURL != "" {
					t.Fatalf("expected empty directURL, got %q", directURL)
				}
			})
		}
	})
}

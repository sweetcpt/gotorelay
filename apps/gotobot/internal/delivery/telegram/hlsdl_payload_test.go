package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func buildTestURL(scheme, host, path string) string {
	return (&url.URL{Scheme: scheme, Host: host, Path: path}).String()
}

func TestParseHLSDLPayloadAndSiteBucket(t *testing.T) {
	mediaURL := buildTestURL("https", "cdn.invalid", "/abc/1080p/video.m3u8")
	refererURL := buildTestURL("https", "missav.invalid", "/dm1/demo-123") + "#frag"
	q := url.Values{
		"url":     {mediaURL},
		"referer": {refererURL},
		"title":   {"DEMO/123: 100% Clip"},
		"quality": {"1080p"},
		"ua":      {"TestAgent/1.0"},
		"engine":  {"N_m3u8DL-RE"},
	}
	raw := "hlsdl-tg://v1?" + q.Encode()
	if !isHLSDLPastedPayload(raw) {
		t.Fatalf("expected payload to be detected")
	}
	got, err := parseHLSDLPayload(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.URL != mediaURL {
		t.Fatalf("unexpected url: %s", got.URL)
	}
	if got.Engine != "yt-dlp" || got.RequestedEngine != "N_m3u8DL-RE" {
		t.Fatalf("unexpected engines: engine=%s requested=%s", got.Engine, got.RequestedEngine)
	}
	wantRef := buildTestURL("https", "missav.invalid", "/dm1/demo-123")
	if got.Referer != wantRef {
		t.Fatalf("unexpected referer: %s", got.Referer)
	}
	wantOrigin := buildTestURL("https", "missav.invalid", "")
	if got.Origin != wantOrigin {
		t.Fatalf("unexpected origin: %s", got.Origin)
	}
	if got.SiteBucket != "missav" {
		t.Fatalf("expected site bucket missav, got %q", got.SiteBucket)
	}
	if got.Title != "DEMO_123_ 100% Clip_1080p" {
		t.Fatalf("unexpected title: %q", got.Title)
	}
	if esc := escapeYTDLPTemplate(got.Title); esc != "DEMO_123_ 100%% Clip_1080p" {
		t.Fatalf("percent escape failed: %q", esc)
	}
}

func TestSanitizeHLSDLTitleUTF8ByteBudget(t *testing.T) {
	longCJK := strings.Repeat("日本語タイトル", 30) // 210 chars -> 630 UTF-8 bytes
	got := sanitizeHLSDLTitle(longCJK, "1080p")
	if len(got) > hlsdlMaxTitleBytes {
		t.Fatalf("title exceeded byte budget: len=%d > %d (%q)", len(got), hlsdlMaxTitleBytes, got)
	}
	if !strings.HasSuffix(got, "_1080p") {
		t.Fatalf("expected quality suffix preserved, got %q", got)
	}
}

func TestParseHLSDLPayloadRejectsSSRFAndBadURLs(t *testing.T) {
	badTargets := []string{
		(&url.URL{Scheme: "file", Path: "/etc/passwd"}).String(),
		(&url.URL{Scheme: "https", Host: "cdn.invalid", Path: "/v.m3u8", User: url.UserPassword("u", "p")}).String(),
		(&url.URL{Scheme: "http", Host: "localhost:8080", Path: "/a.m3u8"}).String(),
		(&url.URL{Scheme: "http", Host: "127.0.0.1:5244", Path: "/a.m3u8"}).String(),
		(&url.URL{Scheme: "http", Host: "192.168.1.10", Path: "/a.m3u8"}).String(),
		(&url.URL{Scheme: "http", Host: "10.0.0.5", Path: "/a.m3u8"}).String(),
		(&url.URL{Scheme: "http", Host: "169.254.169.254", Path: "/latest/meta-data"}).String(),
		(&url.URL{Scheme: "http", Host: "[::1]:8080", Path: "/a.m3u8"}).String(),
	}
	for _, target := range badTargets {
		if _, err := parseHLSDLPayload("hlsdl-tg://v1?" + url.Values{"url": {target}}.Encode()); err == nil {
			t.Fatalf("expected %q to be rejected", target)
		}
	}
}

func TestBuildYTDLPArgsAndRcloneArgsWithConfig(t *testing.T) {
	mediaURL := buildTestURL("https", "cdn.invalid", "/v.m3u8")
	refURL := buildTestURL("https", "site.invalid", "/watch/1")
	origin := buildTestURL("https", "site.invalid", "")
	p := HLSDLParsedPayload{
		URL:     mediaURL,
		Referer: refURL,
		Origin:  origin,
		UA:      "TestAgent/1.0",
	}
	args := buildYTDLPArgs("/tmp/100%%_out.%(ext)s", p, "")
	want := []string{
		"--no-warnings",
		"--newline",
		"--proxy", "",
		"--concurrent-fragments", "8",
		"--merge-output-format", "mp4",
		"-o", "/tmp/100%%_out.%(ext)s",
		"--referer", refURL,
		"--add-header", "Origin: " + origin,
		"--user-agent", "TestAgent/1.0",
		"--", mediaURL,
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("yt-dlp args mismatch:\ngot:  %#v\nwant: %#v", args, want)
	}

	rcArgs := buildRcloneMoveArgs("/tmp/video.mp4", "teldrive:/NSFW/autovideo/missav", "/home/debian/.config/rclone/rclone.conf")
	wantRC := []string{
		"move",
		"--config", "/home/debian/.config/rclone/rclone.conf",
		"/tmp/video.mp4",
		"teldrive:/NSFW/autovideo/missav",
		"--retries", "3",
		"--low-level-retries", "5",
		"--stats", "5s",
		"--stats-one-line",
	}
	if !reflect.DeepEqual(rcArgs, wantRC) {
		t.Fatalf("rclone args mismatch:\ngot:  %#v\nwant: %#v", rcArgs, wantRC)
	}
}

func TestHLSDLCommandDestStatusAndCancel(t *testing.T) {
	h := &Handler{}
	mgr := h.hlsdlMgr()

	if dest := mgr.resolveRemoteDest("missav"); dest != "teldrive:/NSFW/autovideo/missav" {
		t.Fatalf("default auto-subdir dest = %q", dest)
	}
	if msg, err := h.handleHLSDLCommand([]string{"dest", "gdrive:/Videos"}); err != nil || !strings.Contains(msg, "gdrive:/Videos") {
		t.Fatalf("dest override failed: %q, %v", msg, err)
	}
	if dest := mgr.resolveRemoteDest("missav"); dest != "gdrive:/Videos" {
		t.Fatalf("overridden dest = %q, want gdrive:/Videos", dest)
	}
	if msg, err := h.handleHLSDLCommand([]string{"dest", "--bad-flag"}); err != nil || !strings.Contains(msg, "无效远端目录") {
		t.Fatalf("expected invalid dest rejected, got %q", msg)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled := false
	job := &hlsdlJob{
		ID:       "hlsdl-1",
		Title:    "DEMO_1080p",
		URL:      buildTestURL("https", "cdn.invalid", "/1.m3u8"),
		Dest:     "gdrive:/Videos",
		Stage:    "下载中",
		Progress: "42.0% · 9.5MiB/s",
		QueuedAt: time.Now(),
		CancelFunc: func() {
			canceled = true
			cancel()
		},
	}
	if _, ok := mgr.registerJob(job); !ok {
		t.Fatalf("registerJob failed")
	}
	statusMsg, err := h.handleHLSDLCommand([]string{"status"})
	if err != nil || !strings.Contains(statusMsg, "hlsdl-1") || !strings.Contains(statusMsg, "42.0%") {
		t.Fatalf("unexpected status: %q, %v", statusMsg, err)
	}
	cancelMsg, err := h.handleHLSDLCommand([]string{"cancel", "hlsdl-1"})
	if err != nil || !strings.Contains(cancelMsg, "hlsdl-1") || !canceled || ctx.Err() == nil {
		t.Fatalf("cancel failed: msg=%q canceled=%t ctxErr=%v", cancelMsg, canceled, ctx.Err())
	}

	if msg, err := h.handleHLSDLCommand([]string{"dest", "reset"}); err != nil || !strings.Contains(msg, "恢复默认") {
		t.Fatalf("dest reset failed: %q, %v", msg, err)
	}
	if dest := mgr.resolveRemoteDest("jable"); dest != "teldrive:/NSFW/autovideo/jable" {
		t.Fatalf("reset dest = %q", dest)
	}
}

func TestProgressParsersAndTracker(t *testing.T) {
	if got := parseYTDLPProgressLine("[download]  42.3% of ~ 3.25GiB at   9.80MiB/s ETA 03:12 (frag 700/1670)"); got != "42.3% · 3.25GiB · 9.80MiB/s · ETA 03:12" {
		t.Fatalf("yt-dlp progress = %q", got)
	}
	if got := parseRcloneProgressLine("2026/12/23 09:00:10 INFO  :   143.511 MiB / 143.511 MiB, 100%, 4.058 MiB/s, ETA 0s"); got != "143.511 MiB / 143.511 MiB, 100%, 4.058 MiB/s, ETA 0s" {
		t.Fatalf("rclone progress = %q", got)
	}
	var updates []string
	tr := &lineProgressTracker{
		interval: time.Hour,
		parse:    parseYTDLPProgressLine,
		onUpdate: func(s string) { updates = append(updates, s) },
	}
	tr.WriteChunk([]byte("[download]  10.0% of ~ 1.00GiB at 5.00MiB/s ETA 03:00\n"))
	tr.WriteChunk([]byte("[download]  20.0% of ~ 1.00GiB at 5.00MiB/s ETA 02:30\n"))
	if len(updates) != 1 || !strings.HasPrefix(updates[0], "10.0%") {
		t.Fatalf("expected throttled single update, got %#v", updates)
	}
}

func TestOpenListRefreshAndPlaybackURL(t *testing.T) {
	var gotPath, gotAuth string
	var gotRefresh bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fs/list" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Path    string `json:"path"`
			Refresh bool   `json:"refresh"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		gotPath = body.Path
		gotRefresh = body.Refresh
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer srv.Close()

	dir := openListDirForRemoteDest("teldrive:/NSFW/autovideo/missav", "/teldrive")
	if dir != "/teldrive/NSFW/autovideo/missav" {
		t.Fatalf("openListDir = %q", dir)
	}
	if err := refreshOpenListCache(context.Background(), srv.Client(), srv.URL, "secret-tok", dir); err != nil {
		t.Fatalf("refreshOpenListCache failed: %v", err)
	}
	if gotPath != dir || !gotRefresh || gotAuth != "secret-tok" {
		t.Fatalf("got path=%q refresh=%t auth=%q", gotPath, gotRefresh, gotAuth)
	}
	playURL := buildOpenListPlaybackURL(buildTestURL("https", "pan.invalid", ""), dir, "FC2-123 測試_1080p.mp4")
	wantURL := buildTestURL("https", "pan.invalid", "") + "/teldrive/NSFW/autovideo/missav/FC2-123%20%E6%B8%AC%E8%A9%A6_1080p.mp4"
	if playURL != wantURL {
		t.Fatalf("playURL = %q, want %q", playURL, wantURL)
	}
}

func TestCleanupStaleHLSDLTempDirs(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, hlsdlTempPrefix+"old123")
	keep := filepath.Join(root, "other-dir")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	removed, err := cleanupStaleHLSDLTempDirsIn(root)
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v, want 1 nil", removed, err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale dir still exists")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated dir should remain: %v", err)
	}
}

func TestCollectHLSDLUploadFilesFiltersTempAndPrefersMP4(t *testing.T) {
	dir := t.TempDir()
	mp4 := filepath.Join(dir, "video.mp4")
	part := filepath.Join(dir, "video.mp4.part")
	ytdl := filepath.Join(dir, "video.mp4.ytdl")
	other := filepath.Join(dir, "notes.txt")
	empty := filepath.Join(dir, "empty.mp4")

	for _, f := range []struct {
		path string
		data string
	}{
		{mp4, "123456"},
		{part, "partial"},
		{ytdl, "meta"},
		{other, "hello"},
		{empty, ""},
	} {
		if err := os.WriteFile(f.path, []byte(f.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, total, err := collectHLSDLUploadFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(files, []string{mp4}) || total != 6 {
		t.Fatalf("got files=%v total=%d, want [%s] 6", files, total, mp4)
	}
}

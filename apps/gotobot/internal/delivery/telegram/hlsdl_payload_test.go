package telegram

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gotobot/internal/delivery"
	"gotobot/internal/media/processrun"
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
		"--stats-log-level", "NOTICE",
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

func mp4Box(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

func writeMP4Layout(t *testing.T, path string, faststart bool) {
	t.Helper()
	ftyp := mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isomiso2avc1mp41"))
	moov := mp4Box("moov", []byte("mvhd0000"))
	mdat := mp4Box("mdat", []byte("0123456789"))
	var data []byte
	if faststart {
		data = bytes.Join([][]byte{ftyp, moov, mdat}, nil)
	} else {
		data = bytes.Join([][]byte{ftyp, mdat, moov}, nil)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildHLSDLRemuxArgs(t *testing.T) {
	got := buildHLSDLRemuxArgs("/tmp/in.ts", "/tmp/out.mp4", true)
	want := []string{
		"-y",
		"-fflags", "+genpts",
		"-i", "/tmp/in.ts",
		"-map", "0:v?",
		"-map", "0:a?",
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
		"-bsf:a", "aac_adtstoasc",
		"-movflags", "+faststart",
		"/tmp/out.mp4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remux args mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
	noBSF := buildHLSDLRemuxArgs("/tmp/in.mp4", "/tmp/out.mp4", false)
	for _, a := range noBSF {
		if a == "-bsf:a" || a == "aac_adtstoasc" {
			t.Fatalf("unexpected bsf arg in %#v", noBSF)
		}
	}
}

func TestIsFaststartMP4AndNeedsRemux(t *testing.T) {
	dir := t.TempDir()
	fast := filepath.Join(dir, "fast.mp4")
	slow := filepath.Join(dir, "slow.mp4")
	ts := filepath.Join(dir, "video.ts")
	writeMP4Layout(t, fast, true)
	writeMP4Layout(t, slow, false)
	if err := os.WriteFile(ts, bytes.Repeat([]byte{0x47}, 376), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isFaststartMP4(fast) {
		t.Fatalf("expected faststart mp4 detected")
	}
	if isFaststartMP4(slow) {
		t.Fatalf("moov-at-end mp4 must not be treated as faststart")
	}
	if isFaststartMP4(ts) {
		t.Fatalf("mpegts must not be treated as faststart mp4")
	}
	if hlsdlNeedsRemux(fast) {
		t.Fatalf("faststart mp4 should skip remux")
	}
	if !hlsdlNeedsRemux(slow) || !hlsdlNeedsRemux(ts) {
		t.Fatalf("non-faststart mp4 and ts must need remux")
	}
	if !hlsdlInputNeedsAACADTSToASC(ts) || hlsdlInputNeedsAACADTSToASC(fast) {
		t.Fatalf("unexpected aac_adtstoasc decision")
	}
}

func TestRemuxHLSDLFileSkipsFaststartMP4(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "video.mp4")
	writeMP4Layout(t, input, true)
	calls := 0
	runner := func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		calls++
		return processrun.Result{}, errors.New("should not run")
	}
	finalPath, remuxed, err := remuxHLSDLFile(context.Background(), runner, "t1", input, dir)
	if err != nil || remuxed || finalPath != input || calls != 0 {
		t.Fatalf("skip failed: final=%q remuxed=%t err=%v calls=%d", finalPath, remuxed, err, calls)
	}
}

func TestRemuxHLSDLFileTSFallbackAndCleanup(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "video.ts")
	if err := os.WriteFile(input, []byte("ts-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	runner := func(_ context.Context, _ processrun.Options, name string, args ...string) (processrun.Result, error) {
		calls = append(calls, append([]string(nil), args...))
		out := args[len(args)-1]
		if len(calls) == 1 {
			_ = os.WriteFile(out, []byte("partial"), 0o600)
			return processrun.Result{Combined: "aac_adtstoasc failed"}, errors.New("exit status 1")
		}
		writeMP4Layout(t, out, true)
		return processrun.Result{}, nil
	}
	finalPath, remuxed, err := remuxHLSDLFile(context.Background(), runner, "t2", input, dir)
	if err != nil || !remuxed {
		t.Fatalf("remux failed: final=%q remuxed=%t err=%v", finalPath, remuxed, err)
	}
	wantOut := filepath.Join(dir, "video.mp4")
	if finalPath != wantOut {
		t.Fatalf("final path = %q, want %q", finalPath, wantOut)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 ffmpeg attempts, got %d", len(calls))
	}
	if !reflect.DeepEqual(calls[0][len(calls[0])-5:len(calls[0])-1], []string{"-bsf:a", "aac_adtstoasc", "-movflags", "+faststart"}) {
		t.Fatalf("first attempt missing bsf/faststart: %#v", calls[0])
	}
	if strings.Contains(strings.Join(calls[1], " "), "aac_adtstoasc") {
		t.Fatalf("fallback attempt must not include bsf: %#v", calls[1])
	}
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("source ts should be removed after remux: %v", err)
	}
	if !isFaststartMP4(wantOut) {
		t.Fatalf("remuxed output should be faststart mp4")
	}
}

func TestRemuxHLSDLFileFailureRemovesPartialOutput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "broken.ts")
	if err := os.WriteFile(input, []byte("ts-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		out := args[len(args)-1]
		_ = os.WriteFile(out, []byte("partial"), 0o600)
		return processrun.Result{Combined: "boom"}, errors.New("exit status 1")
	}
	_, remuxed, err := remuxHLSDLFile(context.Background(), runner, "t3", input, dir)
	if err == nil || remuxed {
		t.Fatalf("expected failure, got remuxed=%t err=%v", remuxed, err)
	}
	if _, statErr := os.Stat(input); statErr != nil {
		t.Fatalf("source must remain on failure: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "broken.mp4")); !os.IsNotExist(statErr) {
		t.Fatalf("partial output must be cleaned up: %v", statErr)
	}
}

func TestRemuxHLSDLFileReplacesNonFaststartMP4(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "video.mp4")
	writeMP4Layout(t, input, false)
	runner := func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		out := args[len(args)-1]
		if out == input {
			t.Fatalf("ffmpeg must not write in place")
		}
		writeMP4Layout(t, out, true)
		return processrun.Result{}, nil
	}
	finalPath, remuxed, err := remuxHLSDLFile(context.Background(), runner, "t4", input, dir)
	if err != nil || !remuxed || finalPath != input {
		t.Fatalf("replace failed: final=%q remuxed=%t err=%v", finalPath, remuxed, err)
	}
	if !isFaststartMP4(input) {
		t.Fatalf("replaced input should be faststart mp4")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "video.remux.mp4")); !os.IsNotExist(statErr) {
		t.Fatalf("temp remux output should be moved away: %v", statErr)
	}
}

func TestFormatHLSDLPlaybackHTML(t *testing.T) {
	got := formatHLSDLPlaybackHTML("https://pan.invalid/a b.mp4?x=1&y=2")
	want := `<a href="https://pan.invalid/a b.mp4?x=1&amp;y=2">OpenList 播放</a>`
	if got != want {
		t.Fatalf("playback html = %q, want %q", got, want)
	}
	if formatHLSDLPlaybackHTML("   ") != "" {
		t.Fatalf("empty playURL should produce empty html")
	}
}

func TestBuildOpenListDirectURLAndHLSDLArchiveCard(t *testing.T) {
	direct := buildOpenListDirectURL("https://pan.example.com/", "/TelDrive/NSFW/autovideo/clip 1.mp4", "sig=a+b")
	wantDirect := "https://pan.example.com/d/TelDrive/NSFW/autovideo/clip%201.mp4?sign=sig%3Da%2Bb"
	if direct != wantDirect {
		t.Fatalf("direct url = %q, want %q", direct, wantDirect)
	}
	if buildOpenListDirectURL("https://pan.example.com", "/a.mp4", "") != "" {
		t.Fatalf("missing sign must return empty direct url")
	}

	p := HLSDLParsedPayload{Title: "Demo <1080p>"}
	card := buildHLSDLArchiveCard("hlsdl-1", p, 10<<20, 2*time.Second, 3*time.Second, 5*time.Second, "teldrive:/NSFW/autovideo", []string{"clip.mp4"}, true, "https://pan.example.com/TelDrive/NSFW/autovideo/clip.mp4", direct)
	for _, want := range []string{
		"<code>Demo &lt;1080p&gt;</code>",
		"任务编号：<code>hlsdl-1</code>",
		"faststart：已重封装",
		`网页入口：<a href="https://pan.example.com/TelDrive/NSFW/autovideo/clip.mp4">OpenList 网页</a>`,
		`VLC 直链：<a href="https://pan.example.com/d/TelDrive/NSFW/autovideo/clip%201.mp4?sign=sig%3Da%2Bb">VLC 直链</a>`,
		"\n\n#tgbot #hlsdl_tg",
	} {
		if !strings.Contains(card.Text, want) {
			t.Fatalf("card missing %q: %q", want, card.Text)
		}
	}
	if !strings.HasSuffix(card.Text, "\n\n#tgbot #hlsdl_tg") {
		t.Fatalf("card must end with bottom tags: %q", card.Text)
	}
	if card.WebURL == "" || card.DirectURL != direct {
		t.Fatalf("card button URLs unexpected: web=%q direct=%q", card.WebURL, card.DirectURL)
	}

	already := buildHLSDLArchiveCard("hlsdl-2", p, 10<<20, 1*time.Second, 1*time.Second, 2*time.Second, "teldrive:/NSFW/autovideo", []string{"clip.mp4"}, false, "", "")
	if !strings.Contains(already.Text, "faststart：已是 faststart") {
		t.Fatalf("expected already-faststart status: %q", already.Text)
	}
}

func TestParseFFmpegProgressLineFallback(t *testing.T) {
	line := "frame=45210 fps= 60 q=-1.0 size=  734003KiB time=00:25:13.40 bitrate=3974.1kbits/s speed=1.95x"
	got := parseYTDLPProgressLine(line)
	want := "已写入 734003KiB · 00:25:13 · 1.95x"
	if got != want {
		t.Fatalf("ffmpeg progress = %q, want %q", got, want)
	}
	if parseYTDLPProgressLine("size=N/A time=N/A bitrate=N/A speed=N/A") != "" {
		t.Fatalf("expected empty summary for N/A line")
	}
}

func TestHLSDLFallbackDetailUsesPlainTextWithoutDuplicateTags(t *testing.T) {
	p := HLSDLParsedPayload{Title: "Demo <1080p>"}
	card := buildHLSDLArchiveCard("hlsdl-fb", p, 10<<20, time.Second, 2*time.Second, 3*time.Second, "teldrive:/NSFW/autovideo", []string{"clip.mp4"}, true, "https://pan.example.com/a", "https://pan.example.com/d/a?sign=1&b=2")
	got := hlsdlFallbackDetail(card)
	if strings.Contains(got, "#tgbot") || strings.Contains(got, "#hlsdl_tg") {
		t.Fatalf("fallback detail must strip bottom tags: %q", got)
	}
	if strings.Contains(got, "&amp;") || strings.Contains(got, "&lt;") || strings.Contains(got, "<a href=") {
		t.Fatalf("fallback detail must not contain pre-escaped HTML: %q", got)
	}
	if !strings.Contains(got, "Demo <1080p>") || !strings.Contains(got, "sign=1&b=2") {
		t.Fatalf("fallback detail lost raw title or url: %q", got)
	}
}

func TestHLSDLDirSizeDeduplicatesHardLinksAndSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "video.mp4")
	payload := bytes.Repeat([]byte("a"), 1024)
	if err := os.WriteFile(orig, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	// Hard link must not be double-counted on filesystems that support hard links.
	hardlink := filepath.Join(dir, "video-hardlink.mp4")
	if err := os.Link(orig, hardlink); err != nil {
		t.Logf("hardlink not supported on this filesystem: %v", err)
	}
	// Symlink must be ignored completely.
	symlink := filepath.Join(dir, "video-symlink.mp4")
	_ = os.Symlink(orig, symlink)
	got := hlsdlDirSize(dir)
	if got != int64(len(payload)) {
		t.Fatalf("hlsdlDirSize() = %d, want %d (must not double-count links)", got, len(payload))
	}
}

type stubOpenListLinks struct {
	webURL    string
	directURL string
	err       error
}

func (s stubOpenListLinks) ResolvePlaybackLinks(_ context.Context, _, _ string) (string, string, error) {
	return s.webURL, s.directURL, s.err
}

func TestPostUploadOpenListPreservesWebURLOnDirectLinkError(t *testing.T) {
	tests := []struct {
		name      string
		webURL    string
		err       error
		wantWeb   string
		wantDirect string
	}{
		{
			name:    "missing_sign preserves public web URL",
			webURL:  "https://pan.example.com/tg/clip.mp4",
			err:     &delivery.PlaybackLinkError{Stage: "missing_sign", Dir: "/tg", File: "clip.mp4"},
			wantWeb: "https://pan.example.com/tg/clip.mp4",
		},
		{
			name:   "missing_sign rejects loopback web URL",
			webURL: "http://127.0.0.1:5244/tg/clip.mp4",
			err:    &delivery.PlaybackLinkError{Stage: "missing_sign", Dir: "/tg", File: "clip.mp4"},
		},
		{
			name:   "missing_file hides web button",
			webURL: "https://pan.example.com/tg/clip.mp4",
			err:    &delivery.PlaybackLinkError{Stage: "missing_file", Dir: "/tg", File: "clip.mp4"},
		},
		{
			name:   "refresh error hides web button",
			webURL: "https://pan.example.com/tg/clip.mp4",
			err:    &delivery.PlaybackLinkError{Stage: "refresh", Dir: "/tg", File: "clip.mp4", Err: errors.New("upstream unavailable")},
		},
		{
			name:   "get error hides web button",
			webURL: "https://pan.example.com/tg/clip.mp4",
			err:    &delivery.PlaybackLinkError{Stage: "get", Dir: "/tg", File: "clip.mp4", Err: errors.New("timeout")},
		},
		{
			name:   "unstructured error hides web button",
			webURL: "https://pan.example.com/tg/clip.mp4",
			err:    errors.New("raw error"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{
				openListLinks: stubOpenListLinks{
					webURL: tc.webURL,
					err:    tc.err,
				},
			}
			gotWeb, gotDirect := h.postUploadOpenList(context.Background(), "task-1", "teldrive:/NSFW/autovideo", []string{"clip.mp4"})
			if gotWeb != tc.wantWeb || gotDirect != tc.wantDirect {
				t.Fatalf("got (web=%q, direct=%q), want (web=%q, direct=%q)", gotWeb, gotDirect, tc.wantWeb, tc.wantDirect)
			}
		})
	}
}

func TestPostUploadOpenListEnvFallbackHidesWebURLOnError(t *testing.T) {
	tests := []struct {
		name       string
		refreshOK  bool
		getCode    int
		getSign    string
		wantWeb    bool
		wantDirect bool
	}{
		{name: "refresh error hides web button", refreshOK: false, getCode: 200, getSign: "sig"},
		{name: "get error hides web button", refreshOK: true, getCode: 500, getSign: ""},
		{name: "empty sign preserves web url", refreshOK: true, getCode: 200, getSign: "", wantWeb: true, wantDirect: false},
		{name: "valid sign returns both", refreshOK: true, getCode: 200, getSign: "sig123", wantWeb: true, wantDirect: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/fs/list":
					code := 200
					if !tc.refreshOK {
						code = 500
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": "msg"})
				case "/api/fs/get":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code":    tc.getCode,
						"message": "msg",
						"data":    map[string]any{"sign": tc.getSign},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			t.Setenv("HLSDL_OPENLIST_API", srv.URL)
			t.Setenv("HLSDL_OPENLIST_TOKEN", "tok")
			t.Setenv("HLSDL_OPENLIST_PUBLIC_URL", "https://pan.example.com")
			t.Setenv("HLSDL_OPENLIST_MOUNT", "/tg")
			h := &Handler{}
			gotWeb, gotDirect := h.postUploadOpenList(context.Background(), "task-env", "teldrive:/NSFW/autovideo", []string{"clip.mp4"})
			if (gotWeb != "") != tc.wantWeb || (gotDirect != "") != tc.wantDirect {
				t.Fatalf("got (web=%q, direct=%q), wantWeb=%v wantDirect=%v", gotWeb, gotDirect, tc.wantWeb, tc.wantDirect)
			}
		})
	}
}

func TestHLSDLDirProgressSummaryOmitsSyntheticSpeed(t *testing.T) {
	got := formatHLSDLDirProgressSummary("临时占用", 2*1024*1024*1024)
	if !strings.Contains(got, "临时占用") || !strings.Contains(got, "2.00 GiB") {
		t.Fatalf("unexpected summary: %q", got)
	}
	if strings.Contains(got, "/s") {
		t.Fatalf("summary must not invent network speed from dir deltas: %q", got)
	}
}

func TestHLSDLDirSizeCoexistingIndependentFilesAndTempCleanup(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "video.f137.mp4")
	audio := filepath.Join(dir, "video.f140.m4a")
	merged := filepath.Join(dir, "video.mp4")
	write := func(p string, n int) {
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(video, 1000)
	write(audio, 200)
	write(merged, 1200)
	if got := hlsdlDirSize(dir); got != 2400 {
		t.Fatalf("coexisting independent files dir size = %d, want 2400", got)
	}
	// After yt-dlp removes temporary source streams, dir size drops to final output.
	if err := os.Remove(video); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(audio); err != nil {
		t.Fatal(err)
	}
	if got := hlsdlDirSize(dir); got != 1200 {
		t.Fatalf("after temp cleanup dir size = %d, want 1200", got)
	}
}

func TestPostUploadOpenListRejectsLoopbackEnvFallback(t *testing.T) {
	t.Setenv("HLSDL_OPENLIST_API", "")
	t.Setenv("HLSDL_OPENLIST_TOKEN", "")
	t.Setenv("HLSDL_OPENLIST_PUBLIC_URL", "http://127.0.0.1:5244")
	h := &Handler{}
	webURL, directURL := h.postUploadOpenList(context.Background(), "task-2", "teldrive:/NSFW/autovideo", []string{"clip.mp4"})
	if webURL != "" || directURL != "" {
		t.Fatalf("expected empty URLs for loopback fallback, got web=%q direct=%q", webURL, directURL)
	}
}

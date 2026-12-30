package delivery

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBilibiliFormatHelpersPortedFromY2A(t *testing.T) {
	if got := FormatBilibiliTitle("  \t Hello \n  World  "); got != "Hello World" {
		t.Fatalf("compact title = %q", got)
	}
	if got := FormatBilibiliTitle(""); got != "自动上传视频" {
		t.Fatalf("empty title fallback = %q", got)
	}
	longTitle := strings.Repeat("测", 85)
	formattedTitle := FormatBilibiliTitle(longTitle)
	if utf8.RuneCountInString(formattedTitle) != BilibiliTitleLimit || !strings.HasSuffix(formattedTitle, "...") {
		t.Fatalf("long title = %q (runes=%d)", formattedTitle, utf8.RuneCountInString(formattedTitle))
	}

	rawDesc := "第一行   空格\r\n\r\n\r\nhttps://example.test/v/1\r\n源视频: https://example.test/v/1\r\n\r\n"
	gotDesc := FormatBilibiliDescription(rawDesc, "https://example.test/v/1")
	wantDesc := "第一行 空格\n\n源视频: https://example.test/v/1"
	if gotDesc != wantDesc {
		t.Fatalf("description = %q, want %q", gotDesc, wantDesc)
	}

	longDesc := strings.Repeat("简介", 1100)
	if d := FormatBilibiliDescription(longDesc, ""); utf8.RuneCountInString(d) > BilibiliDescLimit || !strings.HasSuffix(d, "...") {
		t.Fatalf("long desc runes=%d suffix=%q", utf8.RuneCountInString(d), d[len(d)-6:])
	}

	tags := FormatBilibiliTags([]string{
		" 标签A ", "", "标签A", strings.Repeat("长", 25),
		"t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10", "t11", "t12", "t13",
	})
	if len(tags) != BilibiliTagMaxCount {
		t.Fatalf("tag count = %d, want %d (%v)", len(tags), BilibiliTagMaxCount, tags)
	}
	if tags[0] != "标签A" || utf8.RuneCountInString(tags[1]) != BilibiliTagMaxRunes {
		t.Fatalf("unexpected formatted tags: %v", tags)
	}
}

func TestBuildBiliupUploadArgsValidationAndFlags(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	args, title, err := BuildBiliupUploadArgs("/cred/bili.json", 171, Request{
		AccountID:      "bili-main",
		Files:          []string{"/tmp/a.mp4"},
		Title:          "  Live   Replay  ",
		Description:    "Line1\n\nhttps://showroom.example/r/1\nLine2",
		Tags:           []string{"Tag1", "Tag1", "Tag2"},
		SourceURL:      "https://showroom.example/r/1",
		Partition:      20,
		BilibiliLine:   "tx",
		BilibiliSubmit: "web",
		CoverPath:      "/tmp/cover.jpg",
		Dynamic:        "New video",
		DelaySeconds:   28800,
		NoReprint:      true,
	}, []string{"/tmp/a.mp4"}, now)
	if err != nil {
		t.Fatalf("BuildBiliupUploadArgs error: %v", err)
	}
	if title != "Live Replay" {
		t.Fatalf("title = %q", title)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--user-cookie /cred/bili.json",
		"upload --yes",
		"--title Live Replay",
		"--tag Tag1,Tag2",
		"--tid 20",
		"--submit web",
		"--line tx",
		"--cover /tmp/cover.jpg",
		"--dynamic New video",
		"--dtime 1700028800",
		"--no-reprint 1",
		"--copyright 2 --source https://showroom.example/r/1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if args[len(args)-2] != "--" || args[len(args)-1] != "/tmp/a.mp4" {
		t.Fatalf("files tail = %v", args[len(args)-2:])
	}

	// Reject invalid CLI parameters before starting an upload.
	for _, tc := range []struct {
		name string
		req  Request
	}{
		{"bad submit", Request{BilibiliSubmit: "invalid"}},
		{"bad line", Request{BilibiliLine: "badline"}},
		{"bad copyright", Request{Copyright: 9}},
		{"negative dtime", Request{DelaySeconds: -1}},
		{"too short dtime", Request{DelaySeconds: 60}},
		{"just below 4h dtime", Request{DelaySeconds: BilibiliMinDelaySeconds - 1}},
		{"above 15d dtime", Request{DelaySeconds: BilibiliMaxDelaySeconds + 1}},
		{"bad limit", Request{UploadLimit: 99}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := BuildBiliupUploadArgs("cookie.json", 171, tc.req, []string{"v.mp4"}, now); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	// Verify exact 4-hour and 15-day bounds plus immediate (0).
	for _, tc := range []struct {
		name         string
		delaySeconds int
		wantFlag     string
	}{
		{"immediate", 0, ""},
		{"exact 4h lower bound", BilibiliMinDelaySeconds, strconv.FormatInt(now.Unix()+BilibiliMinDelaySeconds, 10)},
		{"exact 15d upper bound", BilibiliMaxDelaySeconds, strconv.FormatInt(now.Unix()+BilibiliMaxDelaySeconds, 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, _, err := BuildBiliupUploadArgs("cookie.json", 171, Request{DelaySeconds: tc.delaySeconds}, []string{"v.mp4"}, now)
			if err != nil {
				t.Fatalf("BuildBiliupUploadArgs(%s) error: %v", tc.name, err)
			}
			idx := slices.Index(args, "--dtime")
			if tc.wantFlag == "" {
				if idx != -1 {
					t.Fatalf("unexpected --dtime flag in %v", args)
				}
				return
			}
			if idx == -1 || idx+1 >= len(args) || args[idx+1] != tc.wantFlag {
				t.Fatalf("expected --dtime %s, got args=%v", tc.wantFlag, args)
			}
		})
	}
}

func TestBiliupUploaderRejectsMissingCoverBeforeCLI(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "video.mp4")
	cred := filepath.Join(dir, "main.json")
	if err := os.WriteFile(media, []byte("mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cred, []byte(`{"token_info":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	u := NewBiliupUploader("biliup", dir, 171)
	u.runUpload = func(_ context.Context, _ string, _ ...string) (string, error) {
		called = true
		return "", nil
	}
	_, err := u.Upload(context.Background(), Request{
		AccountID: "main",
		Files:     []string{media},
		Title:     "demo",
		CoverPath: filepath.Join(dir, "missing-cover.jpg"),
	})
	if err == nil || called {
		t.Fatalf("expected pre-CLI error without calling runUpload, got err=%v called=%t", err, called)
	}
}

func TestClassifyBilibiliError(t *testing.T) {
	for _, tc := range []struct {
		input string
		code  string
	}{
		{"错误代码：603，信息：异常行为", "603"},
		{"preupload returned status code: 406", "406"},
		{"biliup requires native login JSON with token_info", "LOGIN_INVALID"},
		{"submission returned BV but archive readback failed", "UNCERTAIN"},
	} {
		code, hint := ClassifyBilibiliError(tc.input)
		if code != tc.code || hint == "" {
			t.Fatalf("ClassifyBilibiliError(%q) = (%q, %q), want code %q", tc.input, code, hint, tc.code)
		}
	}
}

func verifyBiliupCLIHelpContract(text string) error {
	for _, flag := range []string{"--submit", "--line", "--copyright", "--source", "--tid", "--cover", "--title", "--desc", "--dynamic", "--tag", "--dtime", "--no-reprint"} {
		if !strings.Contains(text, flag) {
			return errors.New("missing flag " + flag)
		}
	}
	if !slices.Contains(allowedBilibiliLines, "tx") || !slices.Contains(allowedBilibiliSubmits, "web") {
		return errors.New("allowed biliup options mismatch")
	}
	return nil
}

func TestBiliupCLIOfflineHelpFixtureContract(t *testing.T) {
	fixture := strings.Join([]string{
		"Usage: biliup upload [OPTIONS] <VIDEO_PATH>...",
		"  --submit <SUBMIT>",
		"  --line <LINE>",
		"  --copyright <COPYRIGHT>",
		"  --source <SOURCE>",
		"  --tid <TID>",
		"  --cover <COVER>",
		"  --title <TITLE>",
		"  --desc <DESC>",
		"  --dynamic <DYNAMIC>",
		"  --tag <TAG>",
		"  --dtime <DTIME>",
		"  --no-reprint",
	}, "\n")
	if err := verifyBiliupCLIHelpContract(fixture); err != nil {
		t.Fatalf("fixture contract failed: %v", err)
	}
	if err := verifyBiliupCLIHelpContract("Usage: biliup upload --title <TITLE>"); err == nil {
		t.Fatal("expected incomplete help text to fail contract check")
	}
}

func TestBiliupCLIOfflineHelpContract(t *testing.T) {
	bin, err := exec.LookPath("biliup")
	if err != nil {
		t.Skip("biliup CLI not installed in PATH")
	}
	out, err := exec.Command(bin, "upload", "--help").CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "invalid choice: 'upload'") && strings.Contains(string(out), "{start,stop,restart}") {
			t.Skip("PATH biliup is Python recorder package, not biliup-rs upload CLI")
		}
		t.Fatalf("biliup upload --help failed: %v\n%s", err, out)
	}
	if err := verifyBiliupCLIHelpContract(string(out)); err != nil {
		t.Fatalf("installed biliup CLI contract mismatch: %v", err)
	}
}

func TestShowroomWatermarkDisabled(t *testing.T) {
	for _, site := range []string{"showroom", "youtube", ""} {
		args, title, err := BuildBiliupUploadArgs("test", 1, Request{SourceSite: site, Title: "SHOWROOM 2026-12-17", BilibiliSubmit: "web"}, []string{"test.mp4"}, time.Time{})
		if err != nil || title != "SHOWROOM 2026-12-17" {
			t.Fatal(err, title)
		}
		i := slices.Index(args, "--extra-fields")
		if site == "showroom" {
			if i < 0 || i+1 >= len(args) || args[i+1] != `{"watermark":{"state":0}}` {
				t.Fatal(args)
			}
		} else if i >= 0 {
			t.Fatal(args)
		}
	}
}

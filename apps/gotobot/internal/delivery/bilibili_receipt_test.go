package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testBV = "BV1234567890"
const testSubmit = `INFO biliup::uploader::bilibili: ResponseData { code: 0, data: Some(Object {"aid": Number(123), "bvid": String("BV1234567890")}), message: "0", ttl: 1 }`
const testArchive = `{"archive":{"bvid":"BV1234567890","title":"recording","state":-1},"videos":[{}]}`

func TestBiliupSubmitEvidence(t *testing.T) {
	wheelLog := strings.Replace(testSubmit, "INFO biliup::uploader::bilibili: ",
		"\x1b[2m2026-12-01 07:40:23\x1b[0m \x1b[32m INFO\x1b[0m ThreadId(01) \x1b[2mcrates/biliup/src/uploader/bilibili.rs:374:\x1b[0m ", 1)
	for _, c := range []struct {
		output string
		ok     bool
	}{
		{testSubmit, true},
		{wheelLog, true},
		{strings.Replace(wheelLog, "uploader/bilibili.rs", "uploader/other.rs", 1), false},
		{strings.Replace(wheelLog, "code: 0", "code: -1", 1), false},
		{`{"code":0,"data":{"bvid":"BV1234567890"}}`, true},
		{"uploaded 100% BV1234567890", false},
		{`{"code":-1,"data":{"bvid":"BV1234567890"}}`, false},
		{testSubmit + "\n" + strings.ReplaceAll(testSubmit, testBV, "BV0987654321"), false},
		{"", false},
	} {
		bv, err := parseBiliupSubmit(c.output)
		if (err == nil) != c.ok || (c.ok && bv != testBV) {
			t.Fatalf("receipt parser: got %q, %v for %q", bv, err, c.output)
		}
	}
}

func TestBiliupArchiveEvidence(t *testing.T) {
	for _, raw := range []string{
		`{}`,
		strings.ReplaceAll(testArchive, testBV, "BV0987654321"),
		strings.ReplaceAll(testArchive, "recording", "other"),
		strings.ReplaceAll(testArchive, "-1", "-2"),
		strings.ReplaceAll(testArchive, "[{}]", "[]"),
		strings.ReplaceAll(testArchive, `,"state":-1`, ""),
	} {
		if _, err := verifyBiliupArchive(raw, testBV, "recording", 1); err == nil {
			t.Fatalf("accepted invalid archive %q", raw)
		}
	}
	if state, err := verifyBiliupArchive(testArchive, testBV, "recording", 1); err != nil || state != -1 {
		t.Fatalf("valid archive: %d %v", state, err)
	}
}

func TestValidateBiliupLoginFileAcceptsSupportedCookieFormats(t *testing.T) {
	dir := t.TempDir()
	for name, contents := range map[string]string{
		"native-token.json": `{"token_info":{"access_token":"fixture"}}`,
		"cookie-list.json":  `[{"name":"SESSDATA","value":"sess","domain":".bilibili.com"},{"name":"bili_jct","value":"csrf","domain":".bilibili.com"},{"name":"DedeUserID","value":"123","domain":".bilibili.com"}]`,
		"cookies.txt":       "# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tTRUE\t0\tSESSDATA\tsess\n.bilibili.com\tTRUE\t/\tFALSE\t0\tbili_jct\tcsrf\n.bilibili.com\tTRUE\t/\tFALSE\t0\tDedeUserID\t123\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if err := validateBiliupLoginFile(path); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`[{"name":"SESSDATA","value":"sess"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateBiliupLoginFile(invalid); err == nil {
		t.Fatal("cookie file missing required authentication fields was accepted")
	}
}

func TestBiliupUploadRequiresReadback(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "video.mp4")
	for path, contents := range map[string]string{
		media:                           "fixture",
		filepath.Join(dir, "test.json"): `[{"name":"SESSDATA","value":"sess","domain":".bilibili.com"},{"name":"bili_jct","value":"csrf","domain":".bilibili.com"},{"name":"DedeUserID","value":"123","domain":".bilibili.com"}]`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, output, archive string
		showErr               error
		wantShow, success     bool
	}{
		{"no receipt", "", "", nil, false, false},
		{"lost lookup", testSubmit, "", errors.New("lookup"), true, false},
		{"wrong archive", testSubmit, "{}", nil, true, false},
		{"verified", testSubmit, testArchive, nil, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := NewBiliupUploader("fixture", dir, 137)
			request := Request{AccountID: "test", Files: []string{media}, Title: "recording"}
			if c.success {
				cover := filepath.Join(dir, "cover.jpg")
				if err := os.WriteFile(cover, []byte("jpg"), 0o600); err != nil {
					t.Fatal(err)
				}
				request.Partition = 20
				request.SourceURL = "https://www.tiktok.com/@creator/video/123"
				request.BilibiliLine = "tx"
				request.BilibiliSubmit = "web"
				request.CoverPath = cover
			}
			calls := 0
			u.runUpload = func(_ context.Context, _ string, args ...string) (string, error) {
				if args[0] != "--user-cookie" || args[1] != filepath.Join(dir, "test.json") || !strings.Contains(strings.Join(args, " "), "upload") || args[len(args)-1] != media {
					t.Fatalf("wrong upload args: %v", args)
				}
				if c.success {
					command := strings.Join(args, " ")
					for _, option := range []string{"--tid 20", "--line tx", "--submit web", "--cover " + request.CoverPath, "--copyright 2 --source " + request.SourceURL} {
						if !strings.Contains(command, option) {
							t.Fatalf("missing TikTok option %q in %v", option, args)
						}
					}
				}
				return c.output, nil
			}
			u.runShow = func(_ context.Context, _ string, args ...string) (string, error) {
				calls++
				if args[0] != "--user-cookie" || args[1] != filepath.Join(dir, "test.json") || args[len(args)-2] != "show" || args[len(args)-1] != testBV {
					t.Fatalf("wrong lookup args: %v", args)
				}
				return c.archive, c.showErr
			}
			result, err := u.Upload(context.Background(), request)
			if (err == nil) != c.success || (calls == 1) != c.wantShow {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
			if c.success {
				if result.ExternalID != testBV || result.ReceiptVerifiedAt.IsZero() || result.RemoteState != "-1" {
					t.Fatalf("missing verified receipt: %+v", result)
				}
			} else if !IsUncertain(err) || !result.ReceiptVerifiedAt.IsZero() || (c.wantShow && result.ExternalID != testBV) {
				t.Fatalf("unsafe outcome: %+v %v", result, err)
			}
		})
	}
}

func TestBiliupUploaderDelayClockBoundsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(media, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test.json"), []byte(`{"token_info":{"access_token":"fixture"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	tSave := time.Unix(1700000000, 0).UTC()
	tUploadDaysLater := tSave.Add(5 * 24 * time.Hour)

	for _, tc := range []struct {
		name         string
		delaySeconds int
		uploadNow    time.Time
		wantDTime    string
		wantErr      bool
	}{
		{"T+14400 at save time", 14400, tSave, strconv.FormatInt(tSave.Unix()+14400, 10), false},
		{"T+14400 five days after save", 14400, tUploadDaysLater, strconv.FormatInt(tUploadDaysLater.Unix()+14400, 10), false},
		{"immediate", 0, tUploadDaysLater, "", false},
		{"15 day upper bound", 15 * 86400, tUploadDaysLater, strconv.FormatInt(tUploadDaysLater.Unix()+15*86400, 10), false},
		{"negative delay rejected", -1, tUploadDaysLater, "", true},
		{"below 4h rejected", 14399, tUploadDaysLater, "", true},
		{"above 15d rejected", 15*86400 + 1, tUploadDaysLater, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := NewBiliupUploader("fixture", dir, 171)
			u.now = func() time.Time { return tc.uploadNow }
			var capturedArgs []string
			uploadCalled := false
			u.runUpload = func(_ context.Context, _ string, args ...string) (string, error) {
				uploadCalled = true
				capturedArgs = append([]string(nil), args...)
				return testSubmit, nil
			}
			u.runShow = func(_ context.Context, _ string, _ ...string) (string, error) {
				return testArchive, nil
			}
			_, err := u.Upload(context.Background(), Request{
				AccountID:    "test",
				Files:        []string{media},
				Title:        "recording",
				SourceURL:    "https://www.showroom-live.com/r/room",
				DelaySeconds: tc.delaySeconds,
			})
			if tc.wantErr {
				if err == nil || uploadCalled {
					t.Fatalf("expected pre-upload validation error without CLI invocation, err=%v called=%t", err, uploadCalled)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected upload error: %v", err)
			}
			idx := slices.Index(capturedArgs, "--dtime")
			if tc.wantDTime == "" {
				if idx != -1 {
					t.Fatalf("expected no --dtime for immediate upload, got %v", capturedArgs)
				}
				for _, unexpected := range []string{"--line", "--submit", "--dynamic", "--no-reprint"} {
					if slices.Contains(capturedArgs, unexpected) {
						t.Fatalf("expected default upload to omit %s, got %v", unexpected, capturedArgs)
					}
				}
				tidIdx := slices.Index(capturedArgs, "--tid")
				if tidIdx == -1 || capturedArgs[tidIdx+1] != "171" {
					t.Fatalf("expected default tid 171, got %v", capturedArgs)
				}
				return
			}
			if idx == -1 || idx+1 >= len(capturedArgs) || capturedArgs[idx+1] != tc.wantDTime {
				t.Fatalf("expected --dtime %s, got %v", tc.wantDTime, capturedArgs)
			}
		})
	}
}

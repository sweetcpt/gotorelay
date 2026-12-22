package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBiliPreuploadLimitEvidence(t *testing.T) {
	for _, c := range []struct {
		log  string
		want bool
	}{
		{"Error: upload rate limit (code: 601): limited", true},
		{`Error: RateLimit { code: 601, message: "limited" }`, true},
		{`ResponseData { code: 21566, data: None, message: "投稿过于频繁，建议将APP升级至最新版" }`, true},
		{testSubmit + "\n" + `ResponseData { code: 21566, data: None, message: "投稿过于频繁" }`, false},
		{"http 601", false},
		{"Error: upload rate limit (code: 601): limited\nother error", false},
		{testSubmit + "\nError: upload rate limit (code: 601): limited", false},
	} {
		if got := provenBiliPreuploadLimit(c.log); got != c.want {
			t.Fatalf("%q: %v", c.log, got)
		}
	}
}

func TestBiliCooldownSurvivesRestartAndPreservesUncertain(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "video.mp4")
	for p, data := range map[string]string{file: "fixture", filepath.Join(dir, "account.json"): `{"token_info":{"access_token":"fixture"}}`} {
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "cooldown.json")
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	calls := 0
	newUploader := func() *BiliupUploader {
		u := NewBiliupUploader("fixture", dir, 137)
		u.CooldownStatePath = path
		u.now = func() time.Time { return now }
		u.runUpload = func(context.Context, string, ...string) (string, error) { calls++; return "", errBiliPreuploadLimit }
		return u
	}
	r := Request{AccountID: "account", Files: []string{file}, Title: "recording"}
	for i := 0; i < 2; i++ {
		_, err := newUploader().Upload(context.Background(), r)
		var cd *BilibiliCooldownError
		if !errors.As(err, &cd) || !cd.Until.Equal(now.Add(30*time.Minute)) || calls != 1 {
			t.Fatalf("i=%d calls=%d err=%v", i, calls, err)
		}
	}
	now = now.Add(30 * time.Minute)
	u := newUploader()
	_, err := u.Upload(context.Background(), r)
	var cd *BilibiliCooldownError
	if !errors.As(err, &cd) || !cd.Until.Equal(now.Add(time.Hour)) || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	now = now.Add(time.Hour)
	u.runUpload = func(context.Context, string, ...string) (string, error) { return "", errors.New("connection lost") }
	if _, err := u.Upload(context.Background(), r); !IsUncertain(err) {
		t.Fatalf("ambiguous failure: %v", err)
	}
}

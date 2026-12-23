package notifyfmt

import (
	"strings"
	"testing"
	"time"
)

func TestTaskStageNormalizesWWWPlatformAndUsesCodeTaskRef(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	message := TaskStage("tgbot", "www.tiktok.com", "开始下载", "1797978579076179336", at)
	lines := strings.Split(message, "\n")
	if len(lines) != 3 {
		t.Fatalf("task stage lines = %q", message)
	}
	if lines[0] != "#tgbot #TikTok" {
		t.Fatalf("header = %q, want #tgbot #TikTok", lines[0])
	}
	if lines[1] != "任务编号：<code>1797978579076179336</code>" {
		t.Fatalf("task ref = %q", lines[1])
	}
	if !strings.Contains(lines[2], "⬇️ 17:00:00 JST 开始下载") {
		t.Fatalf("stage line = %q", lines[2])
	}
}

func TestTaskStageSanitizesHashtagForTelegram(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	message := TaskStage("tgbot", "hlsdl-tg", "开始下载", "hlsdl-abc123", at)
	lines := strings.Split(message, "\n")
	if len(lines) != 3 || lines[0] != "#tgbot #hlsdl_tg" {
		t.Fatalf("header = %q, want #tgbot #hlsdl_tg", message)
	}
}

func TestPlatformNameNormalizesCommonHosts(t *testing.T) {
	for input, want := range map[string]string{
		"www.tiktok.com":    "TikTok",
		"TikTok":            "TikTok",
		"www.instagram.com": "INS",
		"twitter.com":       "X",
		"x":                 "X",
	} {
		if got := PlatformName(input); got != want {
			t.Fatalf("PlatformName(%q) = %q, want %q", input, got, want)
		}
	}
}

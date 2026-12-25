package notifyfmt

import (
	"strings"
	"testing"
	"time"
)

func TestEventFormatUsesOccurrenceTimeAndTaskID(t *testing.T) {
	event := Event{
		Character: "示例成员13", Platform: "X", Stage: "开始下载",
		OccurredAt: time.Date(2026, 11, 23, 8, 47, 4, 0, time.UTC), TaskID: "task-123", Status: "started",
	}
	message := event.Format()
	for _, expected := range []string{"#示例成员13 #X", "任务编号：<code>task-123</code>", "⬇️ 17:47:04 JST 开始下载"} {
		if !strings.Contains(message, expected) {
			t.Fatalf("formatted notice missing %q: %q", expected, message)
		}
	}
}

func TestEventFormatLabelsUncertainDeliveryAndError(t *testing.T) {
	event := Event{
		Character: "Person", Platform: "X", Stage: "转发完成",
		OccurredAt: time.Date(2026, 11, 23, 8, 47, 4, 0, time.UTC), TaskID: "task-456",
		Status: "uncertain", Error: "timeout",
	}
	message := event.Format()
	if !strings.Contains(message, "⚠️ 17:47:04 JST 转发待确认：timeout") || !strings.Contains(message, "任务编号：<code>task-456</code>") {
		t.Fatalf("uncertain notice = %q", message)
	}
}

func TestStageAllowsPlatformOnlyLINKLabel(t *testing.T) {
	at := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	for _, platform := range []string{"joylink", "melink"} {
		message := Stage("", platform, "开始抓取", "", at)
		if !strings.HasPrefix(message, "#"+platform+"\n") || strings.Contains(message, "#任务") {
			t.Fatalf("%s notice = %q", platform, message)
		}
	}
}

func TestPlatformNameNormalizesSubdomainsAndLiveAliases(t *testing.T) {
	cases := map[string]string{
		"vt.tiktok.com":   "TikTok",
		"vm.tiktok.com":   "TikTok",
		"tiktoklive":      "TikTok",
		"youtu.be":        "YouTube",
		"youtubelive":     "YouTube",
		"l.instagram.com": "INS",
		"instagramlive":   "INS",
		"inslive":         "INS",
	}
	for input, want := range cases {
		if got := PlatformName(input); got != want {
			t.Fatalf("PlatformName(%q) = %q, want %q", input, got, want)
		}
	}
}

package telegram

import (
	"strings"
	"testing"
	"time"

	"gotobot/internal/delivery/notifyfmt"
)

func TestMergeProgressTextOrdersEnqueueBeforeDownloadStart(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	started := notifyfmt.TaskStage("tgbot", "tiktok", "开始下载", "task-race", at.Add(time.Second))
	enqueued := notifyfmt.TaskStage("tgbot", "tiktok", "入队", "task-race", at)
	merged := mergeProgressText(started, enqueued)
	if strings.Index(merged, "入队") > strings.Index(merged, "开始下载") {
		t.Fatalf("timeline order = %q", merged)
	}
}

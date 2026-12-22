package worker

import (
	"context"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

type eventCapture struct{ events []string }

func (c *eventCapture) Dispatch(_ context.Context, event, _ string) error {
	c.events = append(c.events, event)
	return nil
}

type progressCaptureForEvents struct {
	recordingNotifier
	count int
}

func (n *progressCaptureForEvents) SendProgress(context.Context, tasks.Target, string) error {
	n.count++
	return nil
}

func TestTaskEventMessageKeepsTaskAndMapsDeliveryOutcomes(t *testing.T) {
	task := tasks.Task{ID: "task-123", Source: tasks.RouteSource{Site: "X", Account: "demo_singer__", ContentID: "post-7"}}
	complete := taskEventMessage(task, "X 交付完成")
	if !strings.Contains(complete, "#demo_singer__ #X") || !strings.Contains(complete, "转发完成") || !strings.Contains(complete, "任务编号：<code>task-123</code>") {
		t.Fatalf("completed event = %q", complete)
	}
	uncertain := taskEventMessage(task, "X 交付结果不确定，需要人工确认：timeout")
	if !strings.Contains(uncertain, "转发结果待确认") || !strings.Contains(uncertain, "timeout") || !strings.Contains(uncertain, "任务编号：<code>task-123</code>") {
		t.Fatalf("uncertain event = %q", uncertain)
	}
	worker := &Worker{personResolver: func(platform, account string) string {
		if strings.EqualFold(platform, "X") && account == "demo_singer__" {
			return "示例成员13"
		}
		return ""
	}}
	bound := worker.taskEventMessage(task, "下载完成")
	if !strings.Contains(bound, "#示例成员13 #X") {
		t.Fatalf("bound person event = %q", bound)
	}
}

func TestWorkerUsesOneNotificationPathWhenEventDispatcherIsConfigured(t *testing.T) {
	progress := &progressCaptureForEvents{}
	events := &eventCapture{}
	w := &Worker{notifier: progress, events: events}
	task := tasks.Task{
		ID: "task-123", Source: tasks.RouteSource{Site: "x", Account: "account", ContentID: "post"},
		Deliveries: []tasks.Delivery{{Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Status: tasks.DeliveryPending}},
	}
	w.sendProgressToActiveDeliveries(context.Background(), task, "任务开始执行")
	w.sendTaskProgress(context.Background(), task, task.Target, "开始转发")
	w.dispatchEvent(context.Background(), "download.start", w.taskEventMessage(task, "下载开始"))
	if progress.count != 0 || len(events.events) != 1 || events.events[0] != "download.start" {
		t.Fatalf("progress sends=%d events=%v", progress.count, events.events)
	}
}

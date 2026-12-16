package notification

import (
	"context"
	"sync"
	"testing"
	"time"

	"gotobot/internal/delivery/telegram"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
)

type testTargetSource struct {
	normal []ops.TelegramTarget
	admin  []ops.TelegramTarget
}

func (s testTargetSource) NotificationTargets(string) []ops.TelegramTarget {
	return append([]ops.TelegramTarget(nil), s.normal...)
}

func (s testTargetSource) ManagementAlertTargets() []ops.TelegramTarget {
	return append([]ops.TelegramTarget(nil), s.admin...)
}

type testNotifier struct {
	mu       sync.Mutex
	targets  []tasks.Target
	texts    []string
	times    []time.Time
	called   chan struct{}
	notReady int
	attempts int
}

func (n *testNotifier) SendText(_ context.Context, target tasks.Target, text string) error {
	n.mu.Lock()
	n.attempts++
	if n.attempts <= n.notReady {
		n.mu.Unlock()
		return telegram.ErrSenderNotReady
	}
	n.targets = append(n.targets, target)
	n.texts = append(n.texts, text)
	n.times = append(n.times, time.Now())
	n.mu.Unlock()
	if n.called != nil {
		n.called <- struct{}{}
	}
	return nil
}

func (n *testNotifier) snapshot() ([]tasks.Target, []string, []time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]tasks.Target(nil), n.targets...), append([]string(nil), n.texts...), append([]time.Time(nil), n.times...)
}

func awaitNotifications(t *testing.T, notifier *testNotifier, count int) ([]tasks.Target, []string) {
	t.Helper()
	for i := 0; i < count; i++ {
		select {
		case <-notifier.called:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for notification %d/%d", i+1, count)
		}
	}
	targets, texts, _ := notifier.snapshot()
	return targets, texts
}

func (n *testNotifier) SendProgress(context.Context, tasks.Target, string) error { return nil }
func (n *testNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	return nil
}
func (n *testNotifier) SendDocument(context.Context, tasks.Target, string, bool) error { return nil }
func (n *testNotifier) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return nil
}
func (n *testNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	return nil
}
func (n *testNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error { return nil }

func TestCookieAlertsUseExistingManagementTargets(t *testing.T) {
	notifier := &testNotifier{called: make(chan struct{}, 8)}
	dispatcher := NewDispatcher(testTargetSource{
		normal: []ops.TelegramTarget{{ID: "rule-target", ChatID: -1001, DisplayName: "rule"}},
		admin:  []ops.TelegramTarget{{ID: "admin-target", ChatID: -1002, DisplayName: "admin"}},
	}, notifier)
	dispatcher.SetMinInterval(time.Millisecond)
	defer dispatcher.Close()
	if err := dispatcher.Dispatch(context.Background(), "cookie.rate_limited", "cooling"); err != nil {
		t.Fatal(err)
	}
	targets, _ := awaitNotifications(t, notifier, 1)
	if len(targets) != 1 || targets[0].Kind != tasks.PeerChannel || targets[0].ID != -1002 {
		t.Fatalf("cookie alert targets = %#v", targets)
	}
	if err := dispatcher.Dispatch(context.Background(), "collector.link.failed", "recheck failed"); err != nil {
		t.Fatal(err)
	}
	targets, _ = awaitNotifications(t, notifier, 1)
	if len(targets) != 2 || targets[1].ID != -1002 {
		t.Fatalf("LINK alert targets = %#v", targets)
	}
	if err := dispatcher.Dispatch(context.Background(), "stream.detected", "normal"); err != nil {
		t.Fatal(err)
	}
	targets, _ = awaitNotifications(t, notifier, 1)
	if len(targets) != 3 || targets[2].Kind != tasks.PeerChannel || targets[2].ID != -1001 {
		t.Fatalf("normal alert targets = %#v", targets)
	}
	if err := dispatcher.Dispatch(context.Background(), "download.start", "stage"); err != nil {
		t.Fatal(err)
	}
	targets, _ = awaitNotifications(t, notifier, 1)
	if len(targets) != 4 || targets[3].ID != -1002 {
		t.Fatalf("stage event did not use the verified management target: %#v", targets)
	}
}

func TestDiskWarningsUseOnlyManagementTargets(t *testing.T) {
	notifier := &testNotifier{called: make(chan struct{}, 8)}
	dispatcher := NewDispatcher(testTargetSource{
		normal: []ops.TelegramTarget{{ID: "rule-target", ChatID: -1001, DisplayName: "rule"}},
		admin:  []ops.TelegramTarget{{ID: "admin-target", ChatID: -1002, DisplayName: "admin"}},
	}, notifier)
	dispatcher.SetMinInterval(time.Millisecond)
	defer dispatcher.Close()
	if err := dispatcher.DispatchDiskWarning(context.Background(), "磁盘空间偏低"); err != nil {
		t.Fatal(err)
	}
	targets, texts := awaitNotifications(t, notifier, 1)
	if len(targets) != 1 || targets[0].Kind != tasks.PeerChannel || targets[0].ID != -1002 {
		t.Fatalf("disk warning targets = %#v", targets)
	}
	if len(texts) != 1 || texts[0] != "磁盘空间偏低" {
		t.Fatalf("disk warning texts = %#v", texts)
	}
}

func TestDispatcherPreservesFIFOAndSpacingPerChat(t *testing.T) {
	notifier := &testNotifier{called: make(chan struct{}, 8)}
	dispatcher := NewDispatcher(testTargetSource{}, notifier)
	dispatcher.SetMinInterval(40 * time.Millisecond)
	defer dispatcher.Close()
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 55}
	for _, text := range []string{"first", "second", "third"} {
		if err := dispatcher.DispatchTo(target, text); err != nil {
			t.Fatal(err)
		}
	}
	_, texts := awaitNotifications(t, notifier, 3)
	if len(texts) != 3 || texts[0] != "first" || texts[1] != "second" || texts[2] != "third" {
		t.Fatalf("chat order = %v", texts)
	}
	_, _, times := notifier.snapshot()
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < 40*time.Millisecond {
			t.Fatalf("same-chat sends too close: %v", times[i].Sub(times[i-1]))
		}
	}
}

func TestDispatcherRetriesWhenTelegramSenderIsNotReady(t *testing.T) {
	notifier := &testNotifier{called: make(chan struct{}, 2), notReady: 1}
	dispatcher := NewDispatcher(testTargetSource{}, notifier)
	dispatcher.SetMinInterval(time.Millisecond)
	defer dispatcher.Close()
	if err := dispatcher.DispatchTo(tasks.Target{Kind: tasks.PeerChannel, ID: 88}, "startup notice"); err != nil {
		t.Fatal(err)
	}
	_, texts := awaitNotifications(t, notifier, 1)
	if len(texts) != 1 || texts[0] != "startup notice" {
		t.Fatalf("retried notification text = %v", texts)
	}
	notifier.mu.Lock()
	attempts := notifier.attempts
	notifier.mu.Unlock()
	if attempts != 2 {
		t.Fatalf("send attempts = %d, want one retry after sender not ready", attempts)
	}
}

type concurrentNotifier struct {
	started chan int64
	release chan struct{}
}

func (n *concurrentNotifier) SendText(_ context.Context, target tasks.Target, _ string) error {
	n.started <- target.ID
	if target.ID == 1 {
		<-n.release
	}
	return nil
}
func (n *concurrentNotifier) SendProgress(context.Context, tasks.Target, string) error { return nil }
func (n *concurrentNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	return nil
}
func (n *concurrentNotifier) SendDocument(context.Context, tasks.Target, string, bool) error {
	return nil
}
func (n *concurrentNotifier) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return nil
}
func (n *concurrentNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	return nil
}
func (n *concurrentNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return nil
}

func TestDispatcherDoesNotBlockOtherChats(t *testing.T) {
	notifier := &concurrentNotifier{started: make(chan int64, 2), release: make(chan struct{})}
	dispatcher := NewDispatcher(testTargetSource{}, notifier)
	defer dispatcher.Close()
	if err := dispatcher.DispatchTo(tasks.Target{Kind: tasks.PeerChannel, ID: 1}, "blocked"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notifier.started:
	case <-time.After(time.Second):
		t.Fatal("first chat did not start")
	}
	if err := dispatcher.DispatchTo(tasks.Target{Kind: tasks.PeerChannel, ID: 2}, "independent"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-notifier.started:
		if id != 2 {
			t.Fatalf("started chat %d while chat 1 is blocked", id)
		}
	case <-time.After(time.Second):
		t.Fatal("second chat was blocked by the first")
	}
	close(notifier.release)
}

func TestDispatcherQueueFullReturnsError(t *testing.T) {
	notifier := &testNotifier{called: make(chan struct{}, 1)}
	dispatcher := NewDispatcher(testTargetSource{}, notifier)
	dispatcher.SetCapacity(1)
	dispatcher.SetMinInterval(time.Hour)
	dispatcher.mu.Lock()
	dispatcher.lastSent[77] = time.Now()
	dispatcher.mu.Unlock()
	defer dispatcher.Close()
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 77}
	if err := dispatcher.DispatchTo(target, "queued"); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.DispatchTo(target, "overflow"); err == nil {
		t.Fatal("expected queue-full error")
	}
}

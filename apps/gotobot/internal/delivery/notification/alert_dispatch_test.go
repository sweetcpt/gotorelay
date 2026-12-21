package notification

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/delivery"
	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
)

type alertTestNotifier struct {
	testNotifier
	err error
}

func (n *alertTestNotifier) SendText(ctx context.Context, target tasks.Target, msg string) error {
	if n.err != nil {
		return n.err
	}
	return n.testNotifier.SendText(ctx, target, msg)
}

func manualAlertDispatcher(t *testing.T, now *time.Time, notifier *alertTestNotifier, path string) *Dispatcher {
	t.Helper()
	d := &Dispatcher{
		source:   testTargetSource{admin: []ops.TelegramTarget{{ChatID: 123}}},
		notifier: notifier,
		now:      func() time.Time { return *now },
		capacity: 2, minInterval: time.Second,
		pending: map[int64][]queuedMessage{}, sending: map[int64]bool{},
		lastSent: map[int64]time.Time{}, alerts: map[alertKey]*alertRecord{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
	}
	if err := d.SetAlertPolicy(path, time.Hour); err != nil {
		t.Fatal(err)
	}
	return d
}

func drainAlertDispatcher(d *Dispatcher) {
	d.flushDue()
	d.wg.Wait()
}

func TestCollectorAlertCooldownRestartsAndRecovery(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "alerts.json")
	n := &alertTestNotifier{}
	d := manualAlertDispatcher(t, &now, n, path)
	ctx := notifyfmt.WithAlertIdentity(context.Background(), "tiktok:fixture", "http_429")
	for i := 0; i < 100; i++ {
		for _, event := range []string{"fetch.start", "fetch.complete", "fetch.result"} {
			if err := d.Dispatch(context.Background(), event, "progress"); err != nil {
				t.Fatal(err)
			}
		}
		if err := d.Dispatch(ctx, "fetch.failed", "first failure"); err != nil {
			t.Fatal(err)
		}
	}
	drainAlertDispatcher(d)
	if _, messages, _ := n.snapshot(); len(messages) != 1 || messages[0] != "first failure" {
		t.Fatalf("first alert messages = %v", messages)
	}
	d.Close()
	d = manualAlertDispatcher(t, &now, n, path)
	now = now.Add(59 * time.Minute)
	if err := d.Dispatch(ctx, "fetch.failed", "still failing"); err != nil || d.total != 0 {
		t.Fatalf("cooldown lost on restart: queue=%d err=%v", d.total, err)
	}
	now = now.Add(time.Minute)
	if err := d.Dispatch(ctx, "fetch.failed", "still failing"); err != nil {
		t.Fatal(err)
	}
	drainAlertDispatcher(d)
	now = now.Add(time.Second)
	for i := 0; i < 2; i++ {
		if err := d.Dispatch(ctx, "fetch.complete", "collector success"); err != nil {
			t.Fatal(err)
		}
		drainAlertDispatcher(d)
	}
	now = now.Add(time.Second)
	if err := d.DispatchTo(tasks.Target{Kind: tasks.PeerChannel, ID: 123}, "direct reply"); err != nil {
		t.Fatal(err)
	}
	drainAlertDispatcher(d)
	_, messages, _ := n.snapshot()
	if len(messages) != 4 || !strings.Contains(messages[1], "合并 100 次") || !strings.Contains(messages[2], "采集已恢复") || messages[3] != "direct reply" {
		t.Fatalf("unexpected messages: %v", messages)
	}
}

func TestCollectorAlertQueueFullAndRestartBeforeSendDoNotSpendCooldown(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "alerts.json")
	n := &alertTestNotifier{}
	d := manualAlertDispatcher(t, &now, n, path)
	d.SetCapacity(1)
	ctx := notifyfmt.WithAlertIdentity(context.Background(), "test:source", "http_500")
	if err := d.DispatchTo(tasks.Target{ID: 123}, "keep direct response"); err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(ctx, "fetch.failed", "first fault"); err == nil {
		t.Fatal("expected queue admission failure")
	}
	drainAlertDispatcher(d)
	if err := d.Dispatch(ctx, "fetch.failed", "next observed fault"); err != nil || d.total != 1 {
		t.Fatalf("first alert blocked after full queue: %v", err)
	}
	d.Close() // Not transmitted; restart must not inherit a cooldown.
	d = manualAlertDispatcher(t, &now, n, path)
	if err := d.Dispatch(ctx, "fetch.failed", "restored first alert"); err != nil {
		t.Fatal(err)
	}
	drainAlertDispatcher(d)
	_, messages, _ := n.snapshot()
	if len(messages) != 2 || messages[0] != "keep direct response" || messages[1] != "restored first alert" {
		t.Fatalf("unexpected messages %v", messages)
	}
}

func TestCollectorAlertDefiniteFailureAndAmbiguityAreDifferent(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "alerts.json")
	n := &alertTestNotifier{err: errors.New("target was rejected")}
	d := manualAlertDispatcher(t, &now, n, path)
	ctx := notifyfmt.WithAlertIdentity(context.Background(), "test:source", "http_500")
	if err := d.Dispatch(ctx, "fetch.failed", "failure"); err != nil {
		t.Fatal(err)
	}
	drainAlertDispatcher(d)
	now = now.Add(time.Second)
	n.err = delivery.NewUncertainError("unconfirmed publication")
	if err := d.Dispatch(ctx, "fetch.failed", "retry allowed"); err != nil || d.total != 1 {
		t.Fatalf("definite failure consumed cooldown: %v", err)
	}
	drainAlertDispatcher(d)
	d.Close()
	d = manualAlertDispatcher(t, &now, n, path)
	if err := d.Dispatch(ctx, "fetch.failed", "do not resend"); err != nil || d.total != 0 {
		t.Fatalf("ambiguous delivery was replayed: %v", err)
	}
}

package collectors

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

func TestReplayFailedWritesDoNotInventDeliveryProgress(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_send", true: "after_send"}[completed], func(t *testing.T) {
			dir := t.TempDir()
			c, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(dir, "replay.json"), History: replayTestHistory{}, Deliverer: &replayTestDeliverer{}})
			if err != nil {
				t.Fatal(err)
			}
			id := replayID("first", "melink:talk-vault", "43")
			r := ReplayRecord{ID: id, Messages: map[string]ReplayMessage{}}
			if completed {
				r.TotalSeen = 1
				r.Messages["key"] = ReplayMessage{Status: ReplayMessageSending}
			}
			c.records[id] = r
			if err := c.saveLocked(); err != nil {
				t.Fatal(err)
			}
			blocker := filepath.Join(dir, "blocker")
			if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
				t.Fatal(err)
			}
			c.path = filepath.Join(blocker, "replay.json")
			if completed {
				err = c.markCompleted(id, "key")
			} else {
				err = c.markSending(id, "key")
			}
			if err == nil {
				t.Fatal("injected persistence failure was ignored")
			}
			got := c.records[id]
			if got.Completed != 0 || got.TotalSeen != r.TotalSeen {
				t.Fatalf("failed write invented counters: %#v", got)
			}
			want := ReplayMessageStatus("")
			if completed {
				want = ReplayMessageSending
			}
			if got.Messages["key"].Status != want {
				t.Fatalf("failed write changed message state to %s, want %s", got.Messages["key"].Status, want)
			}
		})
	}
}

type uncertainReplayDeliverer struct {
	mu       sync.Mutex
	calls    []string
	failKeys map[string]bool
}

func (d *uncertainReplayDeliverer) DeliverReplay(_ context.Context, _ tasks.Target, text string, _ string, _ []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, text)
	for key, fail := range d.failKeys {
		if fail && strings.Contains(text, key) {
			return delivery.NewUncertainError("Telegram connection lost after request")
		}
	}
	return nil
}

func (d *uncertainReplayDeliverer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func TestReplayUncertainMessageQuarantinedWithoutBlockingSubsequentMessages(t *testing.T) {
	mediaDir := t.TempDir()
	mediaFile := filepath.Join(mediaDir, "m1.jpg")
	if err := os.WriteFile(mediaFile, []byte("cached-media"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), mediaDir)
	if err != nil {
		t.Fatal(err)
	}
	p1 := CollectedPost{
		Source:      SourceIdentity{Platform: "melink", Account: "43", ContentID: "one"},
		Text:        "msg-one",
		PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC),
		Media:       []MediaCandidate{{Type: "image", URL: "https://example.com/m1.jpg"}},
	}
	p2 := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "two"}, Text: "msg-two", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)}
	if err := cache.Store(p1, []string{mediaFile}); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(p2, nil); err != nil {
		t.Fatal(err)
	}

	d := &uncertainReplayDeliverer{failKeys: map[string]bool{"msg-one": true}}
	var alerts []string
	var alertMu sync.Mutex
	onUncertain := func(_ context.Context, record ReplayRecord, key, reason string) {
		alertMu.Lock()
		alerts = append(alerts, record.SourceKey+"|"+record.TargetID+"|"+key+"|"+reason)
		alertMu.Unlock()
	}
	cfg := ReplayConfig{Path: filepath.Join(t.TempDir(), "replay.json"), History: cache, Deliverer: d, OnUncertain: onUncertain}
	c, err := NewReplayCoordinator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id := replayID("first", "melink:talk-vault", "43")
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	c.records[id] = ReplayRecord{ID: id, TargetID: "first", SourceKey: "melink:talk-vault", RoomID: "43", Target: target, Status: ReplayCompleted, Messages: map[string]ReplayMessage{}}
	if err := c.run(context.Background(), id, target); err != nil {
		t.Fatalf("expected run to isolate uncertain message and finish cleanly, got %v", err)
	}
	rec, _ := c.Get("first", "melink:talk-vault", "43")
	if rec.Status != ReplayCompleted {
		t.Fatalf("run status = %q, want completed", rec.Status)
	}
	if rec.Messages[p1.ExternalKey()].Status != ReplayMessageUncertain {
		t.Fatalf("M1 status = %q, want uncertain", rec.Messages[p1.ExternalKey()].Status)
	}
	if rec.Messages[p1.ExternalKey()].ErrorCode != "uncertain_delivery" {
		t.Fatalf("M1 error_code = %q, want uncertain_delivery", rec.Messages[p1.ExternalKey()].ErrorCode)
	}
	if rec.Messages[p2.ExternalKey()].Status != ReplayMessageCompleted {
		t.Fatalf("M2 status = %q, want completed", rec.Messages[p2.ExternalKey()].Status)
	}
	if d.count() != 2 {
		t.Fatalf("delivery calls = %d, want 2 (M1 once, M2 once)", d.count())
	}
	if _, err := os.Stat(mediaFile); err != nil {
		t.Fatalf("cached source media for quarantined M1 must be retained: %v", err)
	}
	// Run a second pass — M1 must NOT be re-sent and alert must NOT fire again.
	if err := c.run(context.Background(), id, target); err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	if d.count() != 2 {
		t.Fatalf("quarantined M1 was retried automatically: calls=%d, want 2", d.count())
	}
	alertMu.Lock()
	alertCount := len(alerts)
	alertMu.Unlock()
	if alertCount != 1 {
		t.Fatalf("expected OnUncertain to fire exactly once, got %d (%#v)", alertCount, alerts)
	}
}

func TestReplayResidualSendingTransitionsToUncertainOnRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.json")
	pDone := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "done"}, Text: "done-msg", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}
	pStuck := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "stuck"}, Text: "stuck-msg", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)}
	pNew := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "new"}, Text: "new-msg", PublishedAt: time.Date(2026, 8, 1, 3, 0, 0, 0, time.UTC)}
	d := &uncertainReplayDeliverer{}
	var alerts []string
	onUncertain := func(_ context.Context, record ReplayRecord, key, reason string) {
		alerts = append(alerts, key+"|"+reason)
	}
	c, err := NewReplayCoordinator(ReplayConfig{
		Path:        path,
		History:     replayTestHistory{posts: []CollectedPost{pDone, pStuck, pNew}},
		Deliverer:   d,
		OnUncertain: onUncertain,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := replayID("first", "melink:talk-vault", "43")
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	c.records[id] = ReplayRecord{
		ID:        id,
		TargetID:  "first",
		SourceKey: "melink:talk-vault",
		RoomID:    "43",
		Target:    target,
		Status:    ReplayAttention,
		LastError: "uncertain_delivery",
		Messages: map[string]ReplayMessage{
			pDone.ExternalKey():  {Status: ReplayMessageCompleted, CompletedAt: time.Now()},
			pStuck.ExternalKey(): {Status: ReplayMessageSending, UpdatedAt: time.Now()},
		},
	}
	if err := c.saveLocked(); err != nil {
		t.Fatal(err)
	}

	restarted, err := NewReplayCoordinator(ReplayConfig{
		Path:        path,
		History:     replayTestHistory{posts: []CollectedPost{pDone, pStuck, pNew}},
		Deliverer:   d,
		OnUncertain: onUncertain,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, found := restarted.Get("first", "melink:talk-vault", "43")
	if !found {
		t.Fatal("missing replay record after restart")
	}
	if rec.Messages[pStuck.ExternalKey()].Status != ReplayMessageUncertain {
		t.Fatalf("stuck sending status after restart = %q, want uncertain", rec.Messages[pStuck.ExternalKey()].Status)
	}
	if rec.Messages[pStuck.ExternalKey()].ErrorCode != "interrupted_sending" {
		t.Fatalf("stuck sending error_code = %q, want interrupted_sending", rec.Messages[pStuck.ExternalKey()].ErrorCode)
	}
	if rec.Messages[pDone.ExternalKey()].Status != ReplayMessageCompleted {
		t.Fatalf("completed message changed status: %q", rec.Messages[pDone.ExternalKey()].Status)
	}
	if rec.Status != ReplayCompleted {
		t.Fatalf("legacy attention status should converge to completed on restart, got %q", rec.Status)
	}
	if len(alerts) != 1 {
		t.Fatalf("expected 1 startup alert, got %d (%#v)", len(alerts), alerts)
	}
	handled, err := restarted.DeliverCachedReplay(context.Background(), pNew)
	if !handled || err != nil {
		t.Fatalf("incremental delivery after restart failed: handled=%v err=%v", handled, err)
	}
	if d.count() != 1 || !strings.Contains(d.calls[0], "new-msg") {
		t.Fatalf("expected only new-msg to be delivered after restart, got %#v", d.calls)
	}
	// Restart again: AlertedAt is already set, so no duplicate alert fires.
	if _, err := NewReplayCoordinator(ReplayConfig{
		Path:        path,
		History:     replayTestHistory{posts: []CollectedPost{pDone, pStuck, pNew}},
		Deliverer:   d,
		OnUncertain: onUncertain,
	}); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 {
		t.Fatalf("alert fired again on second restart: %#v", alerts)
	}
}

func TestReplayIncrementalQueueWriteFailureCanRetryWithoutLosingPost(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "replay.json")
	post := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "new"}, Text: "original", PublishedAt: time.Now()}
	deliverer := &replayTestDeliverer{}
	c, err := NewReplayCoordinator(ReplayConfig{Path: path, History: replayTestHistory{posts: []CollectedPost{post}}, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	id := replayID("first", "melink:talk-vault", "43")
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	c.records[id] = ReplayRecord{ID: id, TargetID: "first", SourceKey: "melink:talk-vault", RoomID: "43", Target: target, Status: ReplayCompleted, Messages: map[string]ReplayMessage{}}
	if err := c.saveLocked(); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	c.path = filepath.Join(blocker, "replay.json")
	if err := c.runIncremental(context.Background(), id, target); err == nil {
		t.Fatal("injected queue persistence failure ignored")
	}
	if c.records[id].Status != ReplayCompleted || deliverer.count() != 0 {
		t.Fatal("failed queue write stranded an unsent post in a fake active replay")
	}
	c.path = path
	if handled, err := c.DeliverCachedReplay(context.Background(), post); !handled || err != nil {
		t.Fatalf("retry lost post: handled=%v err=%v", handled, err)
	}
	if deliverer.count() != 1 || c.records[id].Messages[post.ExternalKey()].Status != ReplayMessageCompleted {
		t.Fatal("post not sent exactly once after persistence recovered")
	}
}

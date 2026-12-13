package collectors

import (
	"context"
	"os"
	"path/filepath"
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

type uncertainReplayDeliverer struct{ calls int }

func (d *uncertainReplayDeliverer) DeliverReplay(context.Context, tasks.Target, string, string, []string) error {
	d.calls++
	return delivery.NewUncertainError("Telegram connection lost after request")
}

func TestReplayUncertainResultRemainsBlockedAcrossRestart(t *testing.T) {
	d := &uncertainReplayDeliverer{}
	post := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "one"}, Text: "original", PublishedAt: time.Now()}
	cfg := ReplayConfig{Path: filepath.Join(t.TempDir(), "replay.json"), History: replayTestHistory{posts: []CollectedPost{post}}, Deliverer: d}
	c, err := NewReplayCoordinator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id := replayID("first", "melink:talk-vault", "43")
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	c.records[id] = ReplayRecord{ID: id, TargetID: "first", SourceKey: "melink:talk-vault", RoomID: "43", Target: target, Messages: map[string]ReplayMessage{}}
	if err := c.run(context.Background(), id, target); err == nil {
		t.Fatal("uncertain delivery was reported successful")
	}
	if c.records[id].Messages[post.ExternalKey()].Status != ReplayMessageSending {
		t.Fatal("uncertain send became retryable")
	}
	restarted, err := NewReplayCoordinator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err == nil {
		t.Fatal("uncertain delivery restarted without reconciliation")
	}
	if d.calls != 1 {
		t.Fatalf("delivery calls=%d, want 1", d.calls)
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

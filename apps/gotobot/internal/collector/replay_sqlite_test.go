package collectors

import (
	"context"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

func TestReplaySQLiteLedgerKeepsUncertainMessageBlockedAfterRestart(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir()+"/gotorelay.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	post := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "one"}, Text: "original", PublishedAt: time.Now().UTC()}
	deliverer := &replayTestDeliverer{}
	cfg := ReplayConfig{Persistence: db, History: replayTestHistory{posts: []CollectedPost{post}}, Deliverer: deliverer}
	coordinator, err := NewReplayCoordinator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	id := replayID("target", "melink:43", "43")
	coordinator.records[id] = ReplayRecord{
		ID: id, SourceKey: "melink:43", RoomID: "43", TargetID: "target", Target: target,
		Status: ReplayAttention, LastError: "uncertain_delivery", TotalSeen: 1,
		Messages: map[string]ReplayMessage{post.ExternalKey(): {Status: ReplayMessageSending, UpdatedAt: time.Now().UTC()}},
	}
	if err := coordinator.saveRecordLocked(id); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewReplayCoordinator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	record, found := restarted.Get("target", "melink:43", "43")
	if !found || record.Messages[post.ExternalKey()].Status != ReplayMessageUncertain {
		t.Fatalf("residual sending message was not quarantined as uncertain: found=%v record=%#v", found, record)
	}
	if record.Messages[post.ExternalKey()].ErrorCode != "interrupted_sending" {
		t.Fatalf("quarantined error_code = %q, want interrupted_sending", record.Messages[post.ExternalKey()].ErrorCode)
	}
	if _, err := restarted.Start(context.Background(), "target", target, "melink:43", "43", true, true); err == nil {
		t.Fatal("forced reset bypassed uncertain delivery fence")
	}
	if deliverer.count() != 0 {
		t.Fatalf("replay delivery calls=%d, want 0", deliverer.count())
	}
}

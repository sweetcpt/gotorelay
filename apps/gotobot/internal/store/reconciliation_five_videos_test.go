package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
)

// TestSyntheticFiveVideoReconciliationAndCleanupMatrix exercises five synthetic
// offline video tasks across Bilibili 601 cooldown, timeout-then-reconcile,
// truncated/oversized response with partial target failure, shared artifact
// protection, and on-disk fingerprint mismatch. No external APIs are contacted.
func TestSyntheticFiveVideoReconciliationAndCleanupMatrix(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "gotorelay.db")
	db, err := OpenRuntime(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	writeVideo := func(name, content string) (string, tasks.ArtifactRef) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		return p, tasks.ArtifactRef{
			ID:           "art-" + name,
			Path:         p,
			Owner:        tasks.SourceOwnedByTGBot,
			State:        tasks.ArtifactRetained,
			DeletePolicy: tasks.DeleteAfterRetention,
			SizeBytes:    int64(len(content)),
			SHA256:       fmt.Sprintf("%x", sum),
			RetainUntil:  now.Add(-time.Minute),
			CreatedAt:    now.Add(-time.Hour),
			UpdatedAt:    now.Add(-time.Minute),
		}
	}

	// Video 1: Bilibili 601 cooldown -> deferred/waiting, no fake receipt, file retained.
	v1Path, v1Art := writeVideo("syn-video-01.mp4", "synthetic-video-01-601-cooldown")
	v1 := sqliteRuntimeRecord("syn-video-01", 5)
	v1.CleanupAfter = now.Add(-time.Minute)
	v1.ArtifactPaths = []string{v1Path}
	v1.Artifacts = []tasks.ArtifactRef{v1Art}
	v1.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
		Required: true, Status: tasks.DeliveryWaiting, Error: "Bilibili preupload rejected with code 601; cooldown active",
		UpdatedAt: now.Add(-time.Minute),
	}}
	v1.Task.Deliveries = append([]tasks.Delivery(nil), v1.Deliveries...)
	if _, _, err := ledger.CreateOrGet(v1); err != nil {
		t.Fatal(err)
	}

	// Video 2: Timeout already delivered -> uncertain on restart, blocked from auto-retry, then reconciled -> cleaned.
	v2Path, v2Art := writeVideo("syn-video-02.mp4", "synthetic-video-02-timeout-delivered")
	v2 := sqliteRuntimeRecord("syn-video-02", 5)
	v2.Status = tasks.StatusUploading
	v2.Task.Status = tasks.StatusUploading
	v2.Queue.State = tasks.QueueRunning
	v2.CleanupAfter = now.Add(-time.Minute)
	v2.ArtifactPaths = []string{v2Path}
	v2.Artifacts = []tasks.ArtifactRef{v2Art}
	v2.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
		Required: true, Status: tasks.DeliveryUploading, Attempts: 1, UpdatedAt: now.Add(-2 * time.Minute),
	}}
	v2.Task.Deliveries = append([]tasks.Delivery(nil), v2.Deliveries...)
	if _, _, err := ledger.CreateOrGet(v2); err != nil {
		t.Fatal(err)
	}

	// Video 3: Truncated & oversized responses rejected + partial target failure (Telegram+OpenList ok, Bilibili uncertain).
	var probe map[string]any
	if err := media.DecodeAPIResponse(strings.NewReader(`{"code":0,"data":{"bvid":"BV123`), &probe); err == nil {
		t.Fatal("truncated platform JSON response unexpectedly decoded")
	}
	if err := media.DecodeAPIResponse(bytes.NewReader(bytes.Repeat([]byte("a"), (1<<20)+16)), &probe); !errors.Is(err, media.ErrResponseTooLarge) {
		t.Fatalf("oversized response err=%v, want ErrResponseTooLarge", err)
	}
	v3Path, v3Art := writeVideo("syn-video-03.mp4", "synthetic-video-03-partial-truncated")
	v3 := sqliteRuntimeRecord("syn-video-03", 5)
	v3.Status = tasks.StatusFailed
	v3.Task.Status = tasks.StatusFailed
	v3.Queue.State = tasks.QueueBlocked
	v3.CleanupAfter = now.Add(-time.Minute)
	v3.ArtifactPaths = []string{v3Path}
	v3.Artifacts = []tasks.ArtifactRef{v3Art}
	v3.Deliveries = []tasks.Delivery{
		{
			TargetID: "telegram:main", Platform: tasks.PlatformTelegram, AccountID: "tg-main",
			Required: true, Status: tasks.DeliveryDone, Attempts: 1,
			ExternalID: "tg-msg-03", ExternalURL: "https://t.me/c/100003/3",
			ReceiptVerifiedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		},
		{
			TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "ol-main",
			Required: true, Status: tasks.DeliveryDone, Attempts: 1,
			ExternalID: "ol-03", ExternalURL: "https://files.example.invalid/archive/syn-video-03.mp4",
			RemotePaths: []string{"/archive/syn-video-03.mp4"}, RemoteState: "verified:hash:sha256",
			ReceiptVerifiedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		},
		{
			TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Required: true, Status: tasks.DeliveryUncertain, Attempts: 1,
			Error: "truncated or oversized submit response", UpdatedAt: now.Add(-time.Minute),
		},
	}
	v3.Task.Deliveries = append([]tasks.Delivery(nil), v3.Deliveries...)
	if _, _, err := ledger.CreateOrGet(v3); err != nil {
		t.Fatal(err)
	}

	// Video 4: Shared file across two tasks -> cannot delete while peer task still references file.
	v4Path, v4Art := writeVideo("syn-video-04.mp4", "synthetic-video-04-shared-file")
	v4 := sqliteRuntimeRecord("syn-video-04", 5)
	v4.Status = tasks.StatusDone
	v4.Task.Status = tasks.StatusDone
	v4.Queue.State = tasks.QueueCompleted
	v4.CleanupAfter = now.Add(-time.Minute)
	v4.ArtifactPaths = []string{v4Path}
	v4.Artifacts = []tasks.ArtifactRef{v4Art}
	v4.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
		Required: true, Status: tasks.DeliveryDone, Attempts: 1,
		ExternalID: "BV1Shared004", ExternalURL: "https://www.bilibili.com/video/BV1Shared004",
		RemoteState: "0", ReceiptVerifiedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}}
	v4.Task.Deliveries = append([]tasks.Delivery(nil), v4.Deliveries...)
	if _, _, err := ledger.CreateOrGet(v4); err != nil {
		t.Fatal(err)
	}
	v4Peer := sqliteRuntimeRecord("syn-video-04-peer", 5)
	v4Peer.ArtifactPaths = []string{v4Path}
	if _, _, err := ledger.CreateOrGet(v4Peer); err != nil {
		t.Fatal(err)
	}

	// Video 5: On-disk fingerprint mismatch -> janitor refuses deletion and preserves file.
	v5Path, v5Art := writeVideo("syn-video-05.mp4", "synthetic-video-05-original")
	v5 := sqliteRuntimeRecord("syn-video-05", 5)
	v5.Status = tasks.StatusDone
	v5.Task.Status = tasks.StatusDone
	v5.Queue.State = tasks.QueueCompleted
	v5.CleanupAfter = now.Add(-time.Minute)
	v5.ArtifactPaths = []string{v5Path}
	v5.Artifacts = []tasks.ArtifactRef{v5Art}
	v5.Deliveries = []tasks.Delivery{{
		TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "ol-main",
		Required: true, Status: tasks.DeliveryDone, Attempts: 1,
		ExternalID: "ol-05", ExternalURL: "https://files.example.invalid/archive/syn-video-05.mp4",
		RemotePaths: []string{"/archive/syn-video-05.mp4"}, RemoteState: "verified:range_sample",
		ReceiptVerifiedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}}
	v5.Task.Deliveries = append([]tasks.Delivery(nil), v5.Deliveries...)
	if _, _, err := ledger.CreateOrGet(v5); err != nil {
		t.Fatal(err)
	}
	// Mutate Video 5 on disk after recording capture hash.
	if err := os.WriteFile(v5Path, []byte("synthetic-video-05-mutated!"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate process restart and recovery.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenRuntime(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err = tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(now)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 2 {
		t.Fatalf("startup recovery requeued=%d blocked=%d, want 0 and 2 (v2 + v3)", requeued, blocked)
	}

	// Verify Video 2 transitioned to uncertain and cannot be auto-claimed.
	gotV2, ok := ledger.Get("syn-video-02")
	if !ok || gotV2.Deliveries[0].Status != tasks.DeliveryUncertain || gotV2.Queue.State != tasks.QueueBlocked {
		t.Fatalf("v2 not quarantined as uncertain: %+v", gotV2)
	}
	if claimed, ok, err := db.ClaimNextRuntimeRecord(now, time.Minute, true); err != nil || (ok && claimed.ID == "syn-video-02") {
		t.Fatalf("uncertain v2 was auto-claimed: ok=%t id=%q err=%v", ok, claimed.ID, err)
	}

	// Verify Video 3 preserved per-platform ExternalID, ExternalURL, RemotePaths, RemoteState across restart.
	gotV3, ok := ledger.Get("syn-video-03")
	if !ok || len(gotV3.Deliveries) != 3 {
		t.Fatalf("v3 missing deliveries: %+v", gotV3)
	}
	if gotV3.Deliveries[0].ExternalID != "tg-msg-03" || gotV3.Deliveries[0].ExternalURL != "https://t.me/c/100003/3" {
		t.Fatalf("v3 telegram receipt fields lost: %+v", gotV3.Deliveries[0])
	}
	if gotV3.Deliveries[1].ExternalID != "ol-03" || len(gotV3.Deliveries[1].RemotePaths) != 1 || gotV3.Deliveries[1].RemotePaths[0] != "/archive/syn-video-03.mp4" || gotV3.Deliveries[1].RemoteState != "verified:hash:sha256" {
		t.Fatalf("v3 openlist receipt fields lost: %+v", gotV3.Deliveries[1])
	}
	if gotV3.Deliveries[2].Status != tasks.DeliveryUncertain {
		t.Fatalf("v3 bilibili should remain uncertain: %+v", gotV3.Deliveries[2])
	}

	// Operator explicitly reconciles Video 2 with verified Bilibili receipt.
	var v2DeliveryID string
	if err := db.read.QueryRowContext(ctx, `SELECT id FROM task_deliveries WHERE task_id='syn-video-02'`).Scan(&v2DeliveryID); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSuccess(ctx, v2DeliveryID, Receipt{
		Platform:     "bilibili",
		ExternalID:   "BV1Synth0002",
		ExternalURL:  "https://www.bilibili.com/video/BV1Synth0002",
		RemoteState:  "0",
		VerifiedAt:   now.Unix(),
		ReconciledBy: "operator-sim",
	}, true); err != nil {
		t.Fatalf("reconcile v2 failed: %v", err)
	}
	reconciledV2, ok := ledger.Get("syn-video-02")
	if !ok || reconciledV2.Status != tasks.StatusDone || reconciledV2.Deliveries[0].ExternalID != "BV1Synth0002" || reconciledV2.Deliveries[0].RemoteState != "0" {
		t.Fatalf("v2 reconciliation not reflected: %+v", reconciledV2)
	}

	// Run janitor cleanup across all 5 synthetic videos.
	_ = tasks.NewJanitor(ledger, root, time.Minute).CleanExpired(now.Add(time.Minute))

	// Expected final file states:
	// - v1 (601 cooldown): RETAINED
	// - v2 (reconciled verified Bilibili): DELETED (cleaned)
	// - v3 (partial failure / truncated response uncertain): RETAINED
	// - v4 (shared file with live peer): RETAINED
	// - v5 (fingerprint mismatch on disk): RETAINED
	checks := []struct {
		id          string
		path        string
		wantDeleted bool
	}{
		{"syn-video-01", v1Path, false},
		{"syn-video-02", v2Path, true},
		{"syn-video-03", v3Path, false},
		{"syn-video-04", v4Path, false},
		{"syn-video-05", v5Path, false},
	}
	for _, c := range checks {
		_, statErr := os.Stat(c.path)
		deleted := os.IsNotExist(statErr)
		if deleted != c.wantDeleted {
			t.Errorf("%s deleted=%t want=%t (statErr=%v)", c.id, deleted, c.wantDeleted, statErr)
		}
		rec, _ := ledger.Get(c.id)
		if c.id == "syn-video-02" && rec.Status != tasks.StatusCleaned {
			t.Errorf("reconciled v2 status=%s, want cleaned", rec.Status)
		}
		t.Logf("SYNTHETIC_RESULT id=%s status=%s deleted=%t deliveries=%d", c.id, rec.Status, deleted, len(rec.Deliveries))
	}
}

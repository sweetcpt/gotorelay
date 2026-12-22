package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func sqliteRuntimeRecord(id string, priority int) tasks.Record {
	now := time.Now().UTC().Add(-time.Minute)
	task := tasks.Task{
		ID: id, Kind: tasks.KindForward, Text: "payload", Status: tasks.StatusPending,
		ProducerID: "runtime-test", ExternalKey: id, PayloadClass: tasks.PayloadText,
		Source:          tasks.RouteSource{Site: "x", Account: "acct", ContentID: id},
		SourceOwnership: tasks.SourceOwnedByTGBot,
		Deliveries: []tasks.Delivery{{
			TargetID: "telegram:" + id, Platform: tasks.PlatformTelegram, AccountID: "main",
			Required: true, Status: tasks.DeliveryPending, UpdatedAt: now,
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	record := tasks.RecordForTask(task, "runtime-test", true)
	record.Queue.Priority = priority
	record.Queue.PrioritySet = true
	return record
}

func TestSQLiteLedgerNormalizedStateOverridesStalePayload(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record, existing, err := ledger.CreateOrGetQueued(sqliteRuntimeRecord("stale", 4), now)
	if err != nil || existing {
		t.Fatalf("create existing=%t err=%v", existing, err)
	}
	stalePayload := record
	stalePayload.Status = tasks.StatusPending
	stalePayload.Task.Status = tasks.StatusPending
	stalePayload.Deliveries[0].Status = tasks.DeliveryPending
	stalePayload.Task.Deliveries[0].Status = tasks.DeliveryPending
	stalePayload.Queue.State = tasks.QueuePending
	stalePayload.Queue.Generation = 1
	payload, err := json.Marshal(stalePayload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET payload_json=?,status='partial_uncertain',queue_state='blocked',queue_generation=9 WHERE id=?`, payload, record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET status='uncertain',error_msg='restart ambiguity',updated_at=? WHERE task_id=?`, now.Unix(), record.ID); err != nil {
		t.Fatal(err)
	}
	got, ok := ledger.Get(record.ID)
	if !ok {
		t.Fatal("record missing")
	}
	if got.Status != tasks.StatusFailed || got.Task.Status != tasks.StatusFailed {
		t.Fatalf("normalized task state did not override payload: record=%s task=%s", got.Status, got.Task.Status)
	}
	if len(got.Deliveries) != 1 || got.Deliveries[0].Status != tasks.DeliveryUncertain || got.Task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("normalized delivery did not override payload: %+v", got.Deliveries)
	}
	if got.Queue.State != tasks.QueueBlocked || got.Queue.Generation != 9 {
		t.Fatalf("normalized queue did not override payload: %+v", got.Queue)
	}
}

func TestSQLiteLedgerPreciseRecordStateDoesNotComeFromPayload(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := ledger.CreateOrGetQueued(sqliteRuntimeRecord("phase", 1), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, accepted, err := ledger.MarkQueueRunning(record.ID, record.Queue.Generation, "local", time.Now().UTC()); err != nil || !accepted {
		t.Fatalf("mark running accepted=%t err=%v", accepted, err)
	}
	if _, applied, err := ledger.UpdateActive(record.ID, func(current *tasks.Record) {
		current.Status = tasks.StatusUploading
		current.Deliveries[0].Status = tasks.DeliveryUploading
		current.Deliveries[0].Attempts++
		current.Deliveries[0].UpdatedAt = time.Now().UTC()
	}); err != nil || !applied {
		t.Fatalf("update applied=%t err=%v", applied, err)
	}
	got, ok := ledger.Get(record.ID)
	if !ok || got.Status != tasks.StatusUploading || got.Task.Status != tasks.StatusUploading || got.Deliveries[0].Status != tasks.DeliveryUploading {
		t.Fatalf("precise normalized state lost: %+v", got)
	}
}

func TestSQLiteLedgerAcceptsTagRecordWithoutLegacyFingerprint(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := tasks.Task{ID: "tag", Kind: tasks.KindTag, Site: "x", Tag: "idol", Count: 2, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 42}, Status: tasks.StatusPending, CreatedAt: now, UpdatedAt: now}
	record := tasks.RecordForTask(task, "tag", false)
	if record.RequestFingerprint != "" {
		t.Fatalf("fixture unexpectedly has fingerprint %q", record.RequestFingerprint)
	}
	created, existing, err := ledger.CreateOrGetQueued(record, now)
	if err != nil || existing || created.RequestFingerprint == "" {
		t.Fatalf("created=%+v existing=%t err=%v", created, existing, err)
	}
	duplicate, existing, err := ledger.CreateOrGetQueued(record, now)
	if err != nil || !existing || duplicate.ID != created.ID {
		t.Fatalf("duplicate=%+v existing=%t err=%v", duplicate, existing, err)
	}
}

func TestSQLiteCreateOrGetQueuedPersistsRecordingArtifactMetadataAtomically(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	record := sqliteRuntimeRecord("recording-artifact", 3)
	record.Artifacts = []tasks.ArtifactRef{{
		ID: "artifact-runtime", Path: filepath.Join(t.TempDir(), "recording.mp4"),
		Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactReady,
		SizeBytes: 123456, SHA256: "abcdef0123456789",
		DeletePolicy: tasks.DeleteAfterRetention,
		CreatedAt:    time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}}
	record.ArtifactPaths = []string{record.Artifacts[0].Path}
	created, existing, err := ledger.CreateOrGetQueued(record, time.Now().UTC())
	if err != nil || existing {
		t.Fatalf("create existing=%t err=%v", existing, err)
	}
	var path, sha string
	var size int64
	var managed int
	if err := s.read.QueryRowContext(ctx, `SELECT file_path,file_size,sha256,managed_by_bot FROM task_artifacts WHERE task_id=?`, created.ID).Scan(&path, &size, &sha, &managed); err != nil {
		t.Fatal(err)
	}
	if path != record.Artifacts[0].Path || size != 123456 || sha != "abcdef0123456789" || managed != 1 {
		t.Fatalf("artifact row path=%q size=%d sha=%q managed=%d", path, size, sha, managed)
	}
	got, ok := ledger.Get(created.ID)
	if !ok || len(got.Artifacts) != 1 || got.Artifacts[0].SizeBytes != 123456 || got.Artifacts[0].SHA256 != "abcdef0123456789" || got.Artifacts[0].Owner != tasks.SourceOwnedByTGBot {
		t.Fatalf("artifact metadata lost after read: %+v", got.Artifacts)
	}
}

func TestSQLiteLedgerStartupRecoveryRequeuesOnlyNonExternalizedWork(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	queued, _, err := ledger.CreateOrGetQueued(sqliteRuntimeRecord("safe", 1), now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	fixture := sqliteRuntimeRecord("external", 2)
	fixture.Artifacts = []tasks.ArtifactRef{verifiedFixture(filepath.Join(t.TempDir(), "media.mp4"), "test")}
	external, _, err := ledger.CreateOrGetQueued(fixture, now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET status='running',queue_state='running',queue_generation=3 WHERE id=?`, queued.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET status='running',queue_state='running',queue_generation=5 WHERE id=?`, external.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET status='running',updated_at=? WHERE task_id=?`, now.Add(-time.Second).Unix(), external.ID); err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(now)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 1 || blocked != 1 {
		t.Fatalf("recovery counts requeued=%d blocked=%d", requeued, blocked)
	}
	safe, _ := ledger.Get(queued.ID)
	if safe.Queue.State != tasks.QueuePending || safe.Queue.Generation != 4 || safe.Status != tasks.StatusPending || safe.Deliveries[0].Status != tasks.DeliveryPending {
		t.Fatalf("safe task not requeued conservatively: %+v", safe)
	}
	uncertain, _ := ledger.Get(external.ID)
	if uncertain.Queue.State != tasks.QueueBlocked || uncertain.Queue.Generation != 5 || uncertain.Status != tasks.StatusFailed || uncertain.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("externalized task was not quarantined: %+v", uncertain)
	}
	snapshot := func() string {
		t.Helper()
		var proof string
		if err := s.write.QueryRowContext(ctx, "SELECT json_array(t.updated_at,t.queue_updated_at,t.payload_json,a.id,d.updated_at,d.status) FROM tasks t JOIN task_artifacts a ON a.task_id=t.id JOIN task_deliveries d ON d.task_id=t.id WHERE t.id=?", external.ID).Scan(&proof); err != nil {
			t.Fatal(err)
		}
		return proof
	}
	before := snapshot()
	if n, b, err := ledger.RecoverQueueOnStartup(now.Add(time.Hour)); err != nil || n != 0 || b != 1 || before != snapshot() {
		t.Fatalf("repeat recovery rewrote quarantine: %d %d %v", n, b, err)
	}
	if _, ok, err := ledger.ClaimNextDispatch(now.Add(time.Minute), time.Minute, false); err != nil || !ok {
		t.Fatalf("safe recovered task not claimable: ok=%t err=%v", ok, err)
	}
	if rec, ok, err := ledger.ClaimNextDispatch(now.Add(time.Minute), time.Minute, false); err != nil || ok || rec.ID != "" {
		t.Fatalf("uncertain recovered task became claimable: rec=%+v ok=%t err=%v", rec, ok, err)
	}
}

func TestSQLiteLedgerCleanupClaimBlocksConcurrentReference(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "media.mp4")
	record := sqliteRuntimeRecord("cleanup-owner", 1)
	record.Status = tasks.StatusDone
	record.Task.Status = tasks.StatusDone
	record.CleanupAfter = now.Add(-time.Minute)
	record.ArtifactPaths = []string{path}
	record.Artifacts = []tasks.ArtifactRef{verifiedFixture(path, "test")}
	record.Deliveries[0].Status = tasks.DeliveryDone
	record.Deliveries[0].Attempts = 1
	record.Deliveries[0].UpdatedAt = now.Add(-time.Minute)
	record.Task.Deliveries = append([]tasks.Delivery(nil), record.Deliveries...)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	began, err := ledger.BeginCleanup(record.ID, now)
	if err != nil || !began {
		t.Fatalf("cleanup claim began=%t err=%v", began, err)
	}
	other := sqliteRuntimeRecord("cleanup-racer", 1)
	other.ArtifactPaths = []string{path}
	if _, _, err := ledger.CreateOrGet(other); !errors.Is(err, tasks.ErrTaskBeingCleaned) {
		t.Fatalf("concurrent reference was not blocked: %v", err)
	}
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(path), "alias")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{filepath.Dir(path), filepath.Join(path, "child"), alias} {
		racer := sqliteRuntimeRecord(fmt.Sprintf("racer-%d", i), 1)
		racer.ArtifactPaths = []string{p}
		if _, _, err := ledger.CreateOrGet(racer); !errors.Is(err, tasks.ErrTaskBeingCleaned) {
			t.Fatalf("reference %d admitted: %v", i, err)
		}
	}
	if _, ok, err := s.BeginRuntimeCleanup(record.ID, now); ok || err != nil {
		t.Fatalf("second claim %v %v", ok, err)
	}
	claimed, _ := ledger.Get(record.ID)
	if _, err := s.FinishRuntimeCleanup(record.ID, claimed.Queue.Generation-1, nil); !errors.Is(err, tasks.ErrTaskBeingCleaned) {
		t.Fatalf("stale claim: %v", err)
	}
	if claimed.Status != tasks.StatusCleanupPending || len(claimed.Artifacts) != 1 || claimed.Artifacts[0].State != tasks.ArtifactDeleting {
		t.Fatalf("cleanup claim not reflected in normalized read: %+v", claimed)
	}
}

func TestSQLiteLedgerAbandonThenReleasePersistsTargetDecision(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "artifact.mp4")
	record := sqliteRuntimeRecord("release", 1)
	record.Status = tasks.StatusFailed
	record.Task.Status = tasks.StatusFailed
	record.ArtifactPaths = []string{path}
	record.Deliveries = []tasks.Delivery{
		{TargetID: "telegram:ok", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: now.Add(-time.Minute)},
		{TargetID: "telegram:failed", Platform: tasks.PlatformTelegram, Required: false, Status: tasks.DeliveryFailed, Error: "rejected", UpdatedAt: now.Add(-time.Minute)},
	}
	record.Task.Deliveries = append([]tasks.Delivery(nil), record.Deliveries...)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.AbandonDelivery(record.ID, "telegram:failed", "operator", "give up", now); err != nil {
		t.Fatal(err)
	}
	got, ok := ledger.Get(record.ID)
	if !ok || got.Deliveries[1].Status != tasks.DeliverySkipped || got.Deliveries[1].Abandon == nil || got.Deliveries[1].Abandon.By != "operator" {
		t.Fatalf("abandon not persisted: %+v", got.Deliveries)
	}
	if _, err := ledger.ReleaseMedia(record.ID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = ledger.Get(record.ID)
	if got.Status != tasks.StatusCleanupPending || got.CleanupAfter.Unix() != now.Add(time.Second).Unix() {
		t.Fatalf("release not persisted: status=%s cleanup=%v", got.Status, got.CleanupAfter)
	}
}

func TestSQLiteJanitorFinalizesClaimAndDeletesArtifact(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	media := filepath.Join(root, "media.mp4")
	if err := os.WriteFile(media, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := sqliteRuntimeRecord("janitor", 1)
	record.Status = tasks.StatusDone
	record.Task.Status = tasks.StatusDone
	record.CleanupAfter = now.Add(-time.Minute)
	record.ArtifactPaths = []string{media}
	record.Artifacts = []tasks.ArtifactRef{verifiedFixture(media, "media")}
	record.Deliveries[0].Status = tasks.DeliveryDone
	record.Deliveries[0].Attempts = 1
	record.Deliveries[0].UpdatedAt = now.Add(-time.Minute)
	record.Task.Deliveries = append([]tasks.Delivery(nil), record.Deliveries...)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	janitor := tasks.NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("artifact still exists: %v", err)
	}
	got, ok := ledger.Get(record.ID)
	if !ok || got.Status != tasks.StatusCleaned || len(got.Artifacts) != 1 || got.Artifacts[0].State != tasks.ArtifactDeleted {
		t.Fatalf("cleanup not finalized: %+v", got)
	}
	var claimedAt, cleanedAt int64
	if err := s.read.QueryRowContext(ctx, `SELECT cleanup_claimed_at,cleaned_at FROM task_artifacts WHERE task_id=?`, record.ID).Scan(&claimedAt, &cleanedAt); err != nil {
		t.Fatal(err)
	}
	if claimedAt != 0 || cleanedAt <= 0 {
		t.Fatalf("artifact cleanup columns claim=%d cleaned=%d", claimedAt, cleanedAt)
	}
}

func TestSQLiteLedgerPruneKeepsExistingRetentionContract(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, id := range []string{"old-cleaned", "new-cleaned"} {
		record := sqliteRuntimeRecord(id, 1)
		record.Status = tasks.StatusCleaned
		record.Task.Status = tasks.StatusCleaned
		record.CreatedAt = now.Add(time.Duration(-48+index*24) * time.Hour)
		record.UpdatedAt = record.CreatedAt
		record.Task.CreatedAt = record.CreatedAt
		record.Task.UpdatedAt = record.UpdatedAt
		record.Deliveries[0].Status = tasks.DeliveryDone
		record.Deliveries[0].Attempts = 1
		record.Deliveries[0].UpdatedAt = record.UpdatedAt
		record.Task.Deliveries = append([]tasks.Delivery(nil), record.Deliveries...)
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
	}
	result, err := ledger.Prune(now, tasks.PrunePolicy{MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByMaxCount != 1 {
		t.Fatalf("prune result=%+v", result)
	}
	if _, ok := ledger.Get("old-cleaned"); ok {
		t.Fatal("oldest cleaned record was not pruned")
	}
	if _, ok := ledger.Get("new-cleaned"); !ok {
		t.Fatal("newer cleaned record was pruned")
	}
}

func TestRemotePathSlotsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.db")
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	r := sqliteRuntimeRecord("slots", 1)
	r.Deliveries[0].Platform = tasks.PlatformOpenList
	r.Deliveries[0].RemotePaths = []string{"z", "", "a"}
	r.Task.Deliveries = r.Deliveries
	if _, _, err = l.CreateOrGet(r); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err = tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := l.Get(r.ID)
	if !ok || len(got.Deliveries) != 1 {
		t.Fatal("missing delivery")
	}
	slots := got.Deliveries[0].RemotePaths
	if len(slots) != 3 || slots[0] != "z" || slots[1] != "" || slots[2] != "a" {
		t.Fatalf("slots=%q", slots)
	}
}

func TestSQLitePruneAdvancesPastFirstPage(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 131; i++ {
		r := sqliteRuntimeRecord(fmt.Sprintf("page-%03d", i), 1)
		r.Status = tasks.StatusCleaned
		r.Task.Status = r.Status
		r.UpdatedAt = stamp
		r.CreatedAt = stamp
		if _, _, err = l.CreateOrGet(r); err != nil {
			t.Fatal(err)
		}
	}
	result, err := l.Prune(time.Now(), tasks.PrunePolicy{MaxRecords: 1})
	if err != nil || result.ByMaxCount != 130 {
		t.Fatalf("prune=%+v err=%v", result, err)
	}
	if _, ok := l.Get("page-130"); !ok {
		t.Fatal("wrong tie breaker")
	}
}

func TestRuntimeCleanupRefusesUnsafeArtifact(t *testing.T) {
	for _, mode := range []string{"never", "quarantine", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			db, err := Open(t.Context(), filepath.Join(t.TempDir(), "db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			now := time.Now().UTC()
			r := sqliteRuntimeRecord(mode, 1)
			r.Status = tasks.StatusDone
			r.Task.Status = r.Status
			r.CleanupAfter = now.Add(-time.Hour)
			r.Deliveries[0].Status = tasks.DeliveryDone
			r.Deliveries[0].Attempts = 1
			r.Task.Deliveries = r.Deliveries
			for _, name := range []string{"one", "two"} {
				path := filepath.Join(t.TempDir(), name)
				r.ArtifactPaths = append(r.ArtifactPaths, path)
				r.Artifacts = append(r.Artifacts, verifiedFixture(path, "test"))
			}
			switch mode {
			case "never":
				r.Artifacts[1].DeletePolicy = tasks.DeleteNever
			case "quarantine":
				r.Artifacts[1].State = tasks.ArtifactQuarantined
			case "mixed":
				r.Artifacts[1].Owner = tasks.SourceOwnedExternal
			}
			if _, _, err = db.CreateOrGetRuntimeRecord(r); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := db.BeginRuntimeCleanup(r.ID, now); ok || err != nil {
				t.Fatalf("unsafe claim %v %v", ok, err)
			}
		})
	}
}
func TestConcurrentSQLiteClaimAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := OpenRuntime(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, _, err = l.CreateOrGetQueued(sqliteRuntimeRecord("race", 5), now); err != nil {
		t.Fatal(err)
	}
	results := make(chan bool, 16)
	for i := 0; i < 16; i++ {
		go func() {
			_, ok, err := db.ClaimNextRuntimeRecord(now, time.Minute, false)
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	wins := 0
	for i := 0; i < 16; i++ {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("claims=%d", wins)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRuntime(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, _, err = reopened.RecoverRuntimeQueue(now.Add(2 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	r, ok, err := reopened.ClaimNextRuntimeRecord(now.Add(3*time.Minute), time.Minute, false)
	if err != nil || !ok || r.ID != "race" || r.Queue.Priority != 5 {
		t.Fatalf("restart ok=%v id=%s priority=%d err=%v", ok, r.ID, r.Queue.Priority, err)
	}
}

func verifiedFixture(path, data string) tasks.ArtifactRef {
	return tasks.ArtifactRef{Path: path, Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteAfterRetention, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
}

func TestSQLiteJanitorRefusesUnsafeDeletion(t *testing.T) {
	for _, mode := range []string{"uncertain", "failed", "shared", "missing-hash", "invalid-receipt", "hardlink", "changed"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			db, err := Open(t.Context(), filepath.Join(root, "db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			l, err := tasks.NewSQLiteLedger(db)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "source")
			if err = os.WriteFile(path, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			r := sqliteRuntimeRecord("primary", 1)
			r.Status = tasks.StatusDone
			r.Task.Status = r.Status
			r.CleanupAfter = now.Add(-time.Hour)
			r.ArtifactPaths = []string{path}
			r.Artifacts = []tasks.ArtifactRef{verifiedFixture(path, "test")}
			r.Deliveries[0].Status = tasks.DeliveryDone
			r.Deliveries[0].Attempts = 1
			switch mode {
			case "uncertain", "failed":
				d := r.Deliveries[0]
				d.TargetID = "second"
				d.Status = tasks.DeliveryFailed
				if mode == "uncertain" {
					d.Status = tasks.DeliveryUncertain
				}
				r.Deliveries = append(r.Deliveries, d)
			case "missing-hash":
				r.Artifacts[0].SHA256 = ""
			case "changed":
				r.Artifacts[0] = verifiedFixture(path, "diff")
			case "shared", "hardlink":
				other := sqliteRuntimeRecord("other", 1)
				alias := path
				if mode == "hardlink" {
					alias = filepath.Join(root, "alias")
					if err = os.Link(path, alias); err != nil {
						t.Fatal(err)
					}
				}
				other.ArtifactPaths = []string{alias}
				if _, _, err = l.CreateOrGet(other); err != nil {
					t.Fatal(err)
				}
			}
			r.Task.Deliveries = r.Deliveries
			if _, _, err = l.CreateOrGet(r); err != nil {
				t.Fatal(err)
			}
			if mode == "invalid-receipt" {
				if _, err = db.write.Exec("UPDATE task_deliveries SET receipt_at=0 WHERE task_id='primary'"); err != nil {
					t.Fatal(err)
				}
			}
			err = tasks.NewJanitor(l, root, time.Minute).CleanExpired(now)
			if err != nil && mode != "changed" && mode != "hardlink" {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "test" {
				t.Fatalf("lost source: %v", err)
			}
		})
	}
}

func TestWalkRuntimeRecordsPagesAndStops(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "walk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 131; i++ {
		if _, _, err := s.CreateOrGetRuntimeRecord(sqliteRuntimeRecord(fmt.Sprintf("walk-%03d", i), 0)); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{2, 131} {
		count := 0
		err := s.WalkRuntimeRecords(ctx, func(record tasks.Record) bool {
			if record.ID != fmt.Sprintf("walk-%03d", count) {
				t.Errorf("visit %d got %q", count, record.ID)
			}
			count++
			return count < limit
		})
		if err != nil || count != limit {
			t.Fatalf("visited %d of %d, error %v", count, limit, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.WalkRuntimeRecords(canceled, func(tasks.Record) bool {
		t.Error("visited a record after cancellation")
		return true
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v after cancel", err)
	}
}

func TestWalkRuntimeCollectionRecordsFiltersSuccessfulBilibiliTargets(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "collections.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, id := range []string{"collection", "telegram", "pending"} {
		if _, _, err := s.CreateOrGetRuntimeRecord(sqliteRuntimeRecord(id, 0)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE task_deliveries SET status='succeeded' WHERE task_id IN ('collection','telegram');
 UPDATE task_deliveries SET target_type='bilibili' WHERE task_id IN ('collection','pending');
 INSERT INTO task_deliveries(id,task_id,target_type,target_key,status,updated_at) VALUES('second-target','collection','bilibili','other','succeeded',0)`); err != nil {
		t.Fatal(err)
	}
	var ids []string
	err = s.WalkRuntimeCollectionRecords(ctx, func(record tasks.Record) bool {
		ids = append(ids, record.ID)
		return true
	})
	if err != nil || len(ids) != 1 || ids[0] != "collection" {
		t.Fatalf("visited %v, error %v", ids, err)
	}
}

func TestSQLiteLedgerRepeatStartupPreservesQuarantinedUncertainCustomError(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Hour)
	rec := sqliteRuntimeRecord("quarantined-custom", 2)
	rec.Status = tasks.StatusFailed
	rec.Error = "bilibili submit timed out after upload"
	rec.Task.Status = tasks.StatusFailed
	rec.Task.Error = rec.Error
	rec.Queue.State = tasks.QueueBlocked
	rec.Queue.LastError = "manual reconciliation required"
	rec.Queue.UpdatedAt = now
	rec.UpdatedAt = now
	rec.Deliveries[0].Platform = tasks.PlatformBilibili
	rec.Deliveries[0].Status = tasks.DeliveryUncertain
	rec.Deliveries[0].Error = "timeout waiting for bvid"
	rec.Deliveries[0].UpdatedAt = now
	rec.Task.Deliveries = append([]tasks.Delivery(nil), rec.Deliveries...)
	rec.Artifacts = []tasks.ArtifactRef{verifiedFixture(filepath.Join(t.TempDir(), "clip.mp4"), "clip")}
	if _, _, err := ledger.CreateOrGet(rec); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var proof string
		if err := s.read.QueryRowContext(ctx, "SELECT json_array(t.status,t.last_error,t.queue_last_error,t.updated_at,t.queue_updated_at,a.id,d.status,d.error_msg,d.updated_at) FROM tasks t JOIN task_artifacts a ON a.task_id=t.id JOIN task_deliveries d ON d.task_id=t.id WHERE t.id=?", rec.ID).Scan(&proof); err != nil {
			t.Fatal(err)
		}
		return proof
	}
	before := snapshot()
	for i := 0; i < 2; i++ {
		requeued, blocked, err := ledger.RecoverQueueOnStartup(now.Add(time.Duration(i+1) * time.Hour))
		if err != nil || requeued != 0 || blocked != 1 {
			t.Fatalf("pass %d: requeued=%d blocked=%d err=%v", i, requeued, blocked, err)
		}
		if after := snapshot(); after != before {
			t.Fatalf("pass %d rewrote quarantined uncertain task:\nbefore=%s\nafter =%s", i, before, after)
		}
	}
}

func TestSQLiteLedgerRecoverQuarantinesUncertainCompletedWithoutRebuildingArtifacts(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gotorelay.db")
	s, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	rec := sqliteRuntimeRecord("uncertain-completed", 2)
	rec.Status, rec.Error = tasks.StatusFailed, "prior partial uncertain failure"
	rec.Task.Status, rec.Task.Error = tasks.StatusFailed, rec.Error
	rec.Queue.State, rec.Queue.UpdatedAt, rec.UpdatedAt = tasks.QueueCompleted, now, now
	rec.Deliveries[0].Platform, rec.Deliveries[0].Status = tasks.PlatformBilibili, tasks.DeliveryUncertain
	rec.Deliveries[0].Error, rec.Deliveries[0].UpdatedAt = "timeout waiting for bvid", now
	d2 := rec.Deliveries[0]
	d2.Platform, d2.Status, d2.ExternalID, d2.Error = tasks.PlatformTelegram, tasks.DeliverySuccess, "tg-msg-42", ""
	d2.ReceiptVerifiedAt, d2.UpdatedAt = now.Add(-time.Minute), now.Add(-time.Minute)
	rec.Deliveries = append(rec.Deliveries, d2)
	rec.Task.Deliveries = append([]tasks.Delivery(nil), rec.Deliveries...)
	rec.Artifacts = []tasks.ArtifactRef{verifiedFixture(filepath.Join(t.TempDir(), "clip.mp4"), "clip")}
	if _, _, err := ledger.CreateOrGet(rec); err != nil {
		t.Fatal(err)
	}
	readRows := func(st *Store, q string, want int) []string {
		t.Helper()
		rows, err := st.read.QueryContext(ctx, q, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(out) != want {
			t.Fatalf("got %d rows, want %d", len(out), want)
		}
		return out
	}
	same := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	snap := func(st *Store) (tk, ar, dl []string) {
		t.Helper()
		tk = readRows(st, `SELECT json_array(id,dedupe_key,request_fingerprint,site,account,content_id,status,record_state,priority,retry_count,next_attempt_at,cleanup_after,cleanup_attempts,next_cleanup_at,payload_json,last_error,queue_state,queue_generation,queue_priority_set,queue_backend,queue_external_id,queue_scheduled_at,queue_lease_until,queue_enqueued_at,queue_started_at,queue_finished_at,queue_dispatch_attempts,queue_next_dispatch_at,queue_last_error,queue_updated_at,created_at,updated_at) FROM tasks WHERE id=? ORDER BY id`, 1)
		ar = readRows(st, `SELECT json_array(id,task_id,file_path,file_size,sha256,managed_by_bot,artifact_owner,artifact_state,delete_policy,retain_until,metadata_json,cleanup_claimed_at,cleaned_at) FROM task_artifacts WHERE task_id=? ORDER BY id`, 1)
		dl = readRows(st, `SELECT json_array(id,task_id,target_type,target_key,account_id,required,route_state,attempts,manual_decision,remote_paths_json,ordinal,status,external_id,external_url,remote_state,reconciled_by,error_code,error_msg,receipt_at,abandoned_at,abandoned_by,abandon_reason,updated_at) FROM task_deliveries WHERE task_id=? ORDER BY id`, 2)
		return tk, ar, dl
	}
	_, art0, del0 := snap(s)
	rq, bl, err := ledger.RecoverQueueOnStartup(now.Add(time.Hour))
	if err != nil || rq != 0 || bl != 1 {
		t.Fatalf("1st recover: rq=%d bl=%d err=%v", rq, bl, err)
	}
	t1, a1, d1 := snap(s)
	if !same(a1, art0) || !same(d1, del0) {
		t.Fatalf("1st recover touched artifact or receipt:\na %v -> %v\nd %v -> %v", art0, a1, del0, d1)
	}
	var qState string
	var lease int64
	if err := s.read.QueryRowContext(ctx, "SELECT queue_state, queue_lease_until FROM tasks WHERE id=?", rec.ID).Scan(&qState, &lease); err != nil {
		t.Fatal(err)
	}
	if qState != string(tasks.QueueBlocked) || lease != 0 {
		t.Fatalf("expected blocked/lease=0, got %q/%d", qState, lease)
	}
	rq, bl, err = ledger.RecoverQueueOnStartup(now.Add(2 * time.Hour))
	if err != nil || rq != 0 || bl != 1 {
		t.Fatalf("2nd recover: rq=%d bl=%d err=%v", rq, bl, err)
	}
	if t2, a2, d2 := snap(s); !same(t2, t1) || !same(a2, a1) || !same(d2, d1) {
		t.Fatal("2nd recover mutated ledger (including payload_json check)")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	sRestart, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sRestart.Close()
	lRestart, err := tasks.NewSQLiteLedger(sRestart)
	if err != nil {
		t.Fatal(err)
	}
	rq, bl, err = lRestart.RecoverQueueOnStartup(now.Add(3 * time.Hour))
	if err != nil || rq != 0 || bl != 1 {
		t.Fatalf("restart recover: rq=%d bl=%d err=%v", rq, bl, err)
	}
	if t3, a3, d3 := snap(sRestart); !same(t3, t1) || !same(a3, a1) || !same(d3, d1) {
		t.Fatal("restart recover mutated ledger")
	}
}

func TestSQLiteManualTelegramAllowsRedownloadAfterTerminal(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now().UTC()
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}
	makeRecord := func(id, entry, producer, externalKey string) tasks.Record {
		rec := tasks.RecordForTask(tasks.Task{
			ID:          id,
			Kind:        tasks.KindGet,
			ChatID:      target.ID,
			Target:      target,
			URL:         "https://www.tiktok.com/@demo/video/7712432273982868757",
			ProducerID:  producer,
			ExternalKey: externalKey,
			Status:      tasks.StatusPending,
			CreatedAt:   now,
			UpdatedAt:   now,
			Deliveries: []tasks.Delivery{{
				TargetID: "telegram:8",
				Platform: tasks.PlatformTelegram,
				Target:   target,
				Required: true,
				Status:   tasks.DeliveryPending,
			}},
		}, entry, true)
		return rec
	}

	first := makeRecord("tg-1", "telegram", "", "")
	if _, existing, err := s.CreateOrGetRuntimeRecord(first); err != nil || existing {
		t.Fatalf("first create = existing:%v err:%v", existing, err)
	}
	// While still pending/active, duplicate enqueue must be blocked.
	dupActive := makeRecord("tg-dup-active", "telegram", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(dupActive); err != nil || !existing || got.ID != first.ID {
		t.Fatalf("active dup = id:%s existing:%v err:%v", got.ID, existing, err)
	}

	// Mark first record done and completed with succeeded delivery.
	if _, err := s.UpdateRuntimeRecord(first.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusDone
		r.Task.Status = tasks.StatusDone
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-1"
		r.Deliveries[0].ReceiptVerifiedAt = now
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// After terminal completion, manual telegram re-download is allowed.
	second := makeRecord("tg-2", "telegram", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(second); err != nil || existing || got.ID != second.ID {
		t.Fatalf("redownload after done = id:%s existing:%v err:%v", got.ID, existing, err)
	}

	// Updating the retired first record through janitor cleanup states must not
	// hit a UNIQUE conflict or block later manual resends.
	if _, err := s.UpdateRuntimeRecord(first.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusCleanupPending
		r.Task.Status = tasks.StatusCleanupPending
		return nil
	}); err != nil {
		t.Fatalf("save retired first as cleanup_pending failed: %v", err)
	}
	if _, err := s.UpdateRuntimeRecord(second.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusDone
		r.Task.Status = tasks.StatusDone
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-2"
		r.Deliveries[0].ReceiptVerifiedAt = now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	third := makeRecord("tg-3", "telegram", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(third); err != nil || existing || got.ID != third.ID {
		t.Fatalf("redownload after retired cleanup_pending = id:%s existing:%v err:%v", got.ID, existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(first.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusCleaned
		r.Task.Status = tasks.StatusCleaned
		return nil
	}); err != nil {
		t.Fatalf("save retired first as cleaned failed: %v", err)
	}

	// Automated producer task must remain idempotent even after completion.
	prod1 := makeRecord("prod-1", "showroom", "showroom", "room-1:file.mp4")
	if _, existing, err := s.CreateOrGetRuntimeRecord(prod1); err != nil || existing {
		t.Fatalf("prod1 create = existing:%v err:%v", existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(prod1.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusDone
		r.Task.Status = tasks.StatusDone
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliverySuccess
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	prod2 := makeRecord("prod-2", "showroom", "showroom", "room-1:file.mp4")
	if got, existing, err := s.CreateOrGetRuntimeRecord(prod2); err != nil || !existing || got.ID != prod1.ID {
		t.Fatalf("prod dup after done = id:%s existing:%v err:%v", got.ID, existing, err)
	}
}

func TestSQLiteManualTelegramRedownloadConsistencyAndRollback(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "runtime-consistency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now().UTC()
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}
	makeRec := func(id string, kind tasks.Kind, url, producer, extKey string) tasks.Record {
		return tasks.RecordForTask(tasks.Task{
			ID:          id,
			Kind:        kind,
			ChatID:      target.ID,
			Target:      target,
			URL:         url,
			Site:        "instagram",
			Tag:         "demo",
			Count:       2,
			ProducerID:  producer,
			ExternalKey: extKey,
			Status:      tasks.StatusPending,
			CreatedAt:   now,
			UpdatedAt:   now,
			Deliveries: []tasks.Delivery{{
				TargetID: "telegram:8",
				Platform: tasks.PlatformTelegram,
				Target:   target,
				Required: true,
				Status:   tasks.DeliveryPending,
			}},
		}, "telegram", true)
	}
	markDone := func(id string) {
		t.Helper()
		if _, err := s.UpdateRuntimeRecord(id, func(r *tasks.Record) error {
			r.Status = tasks.StatusDone
			r.Task.Status = tasks.StatusDone
			r.Queue.State = tasks.QueueCompleted
			r.Deliveries[0].Status = tasks.DeliverySuccess
			r.Deliveries[0].ExternalID = "msg-" + id
			r.Deliveries[0].ReceiptVerifiedAt = now
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Multiple consecutive manual KindGet re-downloads + accept-failure rollback preserves prior dedupe_key.
	repeatURL := "https://www.tiktok.com/@demo/video/repeat"
	r1 := makeRec("sq-1", tasks.KindGet, repeatURL, "", "")
	if _, existing, err := s.CreateOrGetAndAcceptRuntimeRecord(r1, func(tasks.Task) error { return nil }); err != nil || existing {
		t.Fatalf("sq-1 create = existing:%v err:%v", existing, err)
	}
	markDone(r1.ID)

	r2 := makeRec("sq-2", tasks.KindGet, repeatURL, "", "")
	if _, existing, err := s.CreateOrGetAndAcceptRuntimeRecord(r2, func(tasks.Task) error { return errors.New("queue full") }); err == nil || existing {
		t.Fatalf("sq-2 expected accept error, got existing:%v err:%v", existing, err)
	}
	if _, ok, err := s.GetRuntimeRecord(r2.ID); err != nil || ok {
		t.Fatalf("rolled-back sq-2 should not exist, ok=%v err=%v", ok, err)
	}
	r1AfterRollback, ok, err := s.GetRuntimeRecord(r1.ID)
	if err != nil || !ok || strings.HasPrefix(r1AfterRollback.DedupeKey, "history:") {
		t.Fatalf("rollback must preserve sq-1 dedupe_key, got %q ok=%v err=%v", r1AfterRollback.DedupeKey, ok, err)
	}

	if got, existing, err := s.CreateOrGetAndAcceptRuntimeRecord(r2, func(tasks.Task) error { return nil }); err != nil || existing || got.ID != r2.ID {
		t.Fatalf("sq-2 retry = id:%s existing:%v err:%v", got.ID, existing, err)
	}
	markDone(r2.ID)

	r3 := makeRec("sq-3", tasks.KindGet, repeatURL, "", "")
	if got, existing, err := s.CreateOrGetAndAcceptRuntimeRecord(r3, func(tasks.Task) error { return nil }); err != nil || existing || got.ID != r3.ID {
		t.Fatalf("sq-3 create = id:%s existing:%v err:%v", got.ID, existing, err)
	}
	for _, oldID := range []string{r1.ID, r2.ID} {
		if _, err := s.UpdateRuntimeRecord(oldID, func(r *tasks.Record) error {
			r.Status = tasks.StatusCleaned
			r.Task.Status = tasks.StatusCleaned
			return nil
		}); err != nil {
			t.Fatalf("cleanup update for retired %s failed: %v", oldID, err)
		}
	}

	// 2. KindTag under telegram entry must stay deduplicated after done.
	tag1 := makeRec("tag-1", tasks.KindTag, "", "", "")
	if _, existing, err := s.CreateOrGetRuntimeRecord(tag1); err != nil || existing {
		t.Fatalf("tag-1 create = existing:%v err:%v", existing, err)
	}
	markDone(tag1.ID)
	tag2 := makeRec("tag-2", tasks.KindTag, "", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(tag2); err != nil || !existing || got.ID != tag1.ID {
		t.Fatalf("KindTag dup must be blocked, got id:%s existing:%v err:%v", got.ID, existing, err)
	}

	// 3. Single-sided ProducerID or ExternalKey must stay deduplicated even when Entry=telegram.
	for _, tc := range []struct {
		id, url, producer, extKey string
	}{
		{"only-prod", "https://www.tiktok.com/@demo/video/onlyprod", "showroom", ""},
		{"only-ext", "https://www.tiktok.com/@demo/video/onlyext", "", "ext-only-1"},
	} {
		first := makeRec(tc.id+"-1", tasks.KindGet, tc.url, tc.producer, tc.extKey)
		if _, existing, err := s.CreateOrGetRuntimeRecord(first); err != nil || existing {
			t.Fatalf("%s create = existing:%v err:%v", tc.id, existing, err)
		}
		markDone(first.ID)
		dup := makeRec(tc.id+"-2", tasks.KindGet, tc.url, tc.producer, tc.extKey)
		if got, existing, err := s.CreateOrGetRuntimeRecord(dup); err != nil || !existing || got.ID != first.ID {
			t.Fatalf("%s dup must be blocked, got id:%s existing:%v err:%v", tc.id, got.ID, existing, err)
		}
	}

	// 4. Uncertain delivery and canceled task must stay blocked.
	unc := makeRec("unc-1", tasks.KindGet, "https://www.tiktok.com/@demo/video/unc", "", "")
	if _, existing, err := s.CreateOrGetRuntimeRecord(unc); err != nil || existing {
		t.Fatalf("unc create = existing:%v err:%v", existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(unc.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusDone
		r.Task.Status = tasks.StatusDone
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliveryUncertain
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	uncDup := makeRec("unc-2", tasks.KindGet, "https://www.tiktok.com/@demo/video/unc", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(uncDup); err != nil || !existing || got.ID != unc.ID {
		t.Fatalf("uncertain dup must be blocked, got id:%s existing:%v err:%v", got.ID, existing, err)
	}

	can := makeRec("can-1", tasks.KindGet, "https://www.tiktok.com/@demo/video/can", "", "")
	if _, existing, err := s.CreateOrGetRuntimeRecord(can); err != nil || existing {
		t.Fatalf("can create = existing:%v err:%v", existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(can.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusCanceled
		r.Task.Status = tasks.StatusCanceled
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliverySkipped
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	canDup := makeRec("can-2", tasks.KindGet, "https://www.tiktok.com/@demo/video/can", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(canDup); err != nil || !existing || got.ID != can.ID {
		t.Fatalf("canceled dup must be blocked, got id:%s existing:%v err:%v", got.ID, existing, err)
	}

	// 5. Cleaned KindTag and non-retryable failed KindGet after a delivery attempt must stay blocked.
	cleanedTag := makeRec("tag-cleaned-1", tasks.KindTag, "", "", "")
	cleanedTag.Task.Tag = "cleaned-tag"
	cleanedTag.DedupeKey = tasks.DedupeKey(cleanedTag.Task)
	cleanedTag.RequestFingerprint = ""
	if _, existing, err := s.CreateOrGetRuntimeRecord(cleanedTag); err != nil || existing {
		t.Fatalf("cleanedTag create = existing:%v err:%v", existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(cleanedTag.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusCleaned
		r.Task.Status = tasks.StatusCleaned
		r.Queue.State = tasks.QueueCompleted
		r.Deliveries[0].Status = tasks.DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-tag-cleaned"
		r.Deliveries[0].ReceiptVerifiedAt = now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cleanedTagDup := makeRec("tag-cleaned-2", tasks.KindTag, "", "", "")
	cleanedTagDup.Task.Tag = "cleaned-tag"
	cleanedTagDup.DedupeKey = tasks.DedupeKey(cleanedTagDup.Task)
	cleanedTagDup.RequestFingerprint = ""
	if got, existing, err := s.CreateOrGetRuntimeRecord(cleanedTagDup); err != nil || !existing || got.ID != cleanedTag.ID {
		t.Fatalf("cleaned KindTag dup must be blocked in SQLite, got id:%s existing:%v err:%v", got.ID, existing, err)
	}

	attemptedFail := makeRec("att-fail-1", tasks.KindGet, "https://www.tiktok.com/@demo/video/attempted-fail", "", "")
	if _, existing, err := s.CreateOrGetRuntimeRecord(attemptedFail); err != nil || existing {
		t.Fatalf("attemptedFail create = existing:%v err:%v", existing, err)
	}
	if _, err := s.UpdateRuntimeRecord(attemptedFail.ID, func(r *tasks.Record) error {
		r.Status = tasks.StatusFailed
		r.Task.Status = tasks.StatusFailed
		r.Queue.State = tasks.QueueCompleted
		r.ArtifactPaths = nil
		r.Deliveries[0].Status = tasks.DeliveryFailed
		r.Deliveries[0].Attempts = 1
		r.Deliveries[0].Error = "upload rejected"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	attemptedFailDup := makeRec("att-fail-2", tasks.KindGet, "https://www.tiktok.com/@demo/video/attempted-fail", "", "")
	if got, existing, err := s.CreateOrGetRuntimeRecord(attemptedFailDup); err != nil || !existing || got.ID != attemptedFail.ID {
		t.Fatalf("attempted non-retryable failed dup must be blocked in SQLite, got id:%s existing:%v err:%v", got.ID, existing, err)
	}
}

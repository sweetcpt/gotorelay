package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newRollbackLedger builds a ledger plus its on-disk path so tests can prove
// memory, disk and restart views stay identical when persistence fails.
func newRollbackLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "task-ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	return ledger, path
}

func dumpRecord(t *testing.T, record Record) string {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func diskLedgerBytes(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func injectSaveFailure(ledger *Ledger) func() {
	ledger.saveHook = func() error { return errors.New("injected disk failure") }
	return func() { ledger.saveHook = nil }
}

// reloadAndDump re-opens the ledger from disk and dumps the record: this is
// the restart view. Load-time normalization backfills display metadata, so
// restart consistency means "the failed operation did not change what a
// restart produces", not byte-identical internal structs.
func reloadAndDump(t *testing.T, path, id string) string {
	t.Helper()
	reloaded, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	return dumpRecord(t, mustRecord(t, reloaded, id))
}

// TestAbandonDeliveryRollsBackWhenPersistenceFails pins P0-1: a failed save
// must leave the in-memory record exactly as it was — the operator must not
// see a skipped/abandoned delivery that the ledger never recorded.
func TestAbandonDeliveryRollsBackWhenPersistenceFails(t *testing.T) {
	ledger, path := newRollbackLedger(t)
	root := filepath.Dir(path)
	artifact := filepath.Join(root, "rollback-abandon.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "rollback-abandon", Kind: KindGet, URL: "https://example.test/r", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("rollback-abandon", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Time{}
		record.Deliveries = []Delivery{
			successDelivery("telegram", true),
			{TargetID: "bilibili", Required: false, Status: DeliveryFailed, Error: "upload timeout", Target: Target{Kind: PeerChannel, ID: 2}},
		}
	}); err != nil {
		t.Fatal(err)
	}
	before := dumpRecord(t, mustRecord(t, ledger, "rollback-abandon"))
	beforeDisk := diskLedgerBytes(t, path)
	beforeRestart := reloadAndDump(t, path, "rollback-abandon")

	restore := injectSaveFailure(ledger)
	_, err := ledger.AbandonDelivery("rollback-abandon", "bilibili", "tester", "channel retired", time.Now().UTC())
	if err == nil {
		t.Fatal("expected the injected save failure to surface")
	}
	restore()

	after := dumpRecord(t, mustRecord(t, ledger, "rollback-abandon"))
	if after != before {
		t.Fatalf("in-memory record changed despite the failed save:\nbefore=%s\nafter=%s", before, after)
	}
	if disk := diskLedgerBytes(t, path); disk != beforeDisk {
		t.Fatal("on-disk ledger changed despite the failed save")
	}
	if restart := reloadAndDump(t, path, "rollback-abandon"); restart != beforeRestart {
		t.Fatal("restart view differs from the pre-failure state")
	}

	// Without the fault the same call succeeds, proving the failure was the
	// injected one and the rollback did not brick the record.
	if _, err := ledger.AbandonDelivery("rollback-abandon", "bilibili", "tester", "channel retired", time.Now().UTC()); err != nil {
		t.Fatalf("retry after the injected failure: %v", err)
	}
}

// TestReleaseMediaRollsBackWhenPersistenceFails pins the same transaction rule
// for ReleaseMedia, including that the janitor must not treat the record as
// releasable after a failed release.
func TestReleaseMediaRollsBackWhenPersistenceFails(t *testing.T) {
	ledger, path := newRollbackLedger(t)
	root := filepath.Dir(path)
	artifact := filepath.Join(root, "rollback-release.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "rollback-release", Kind: KindGet, URL: "https://example.test/r2", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("rollback-release", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.Deliveries = []Delivery{successDelivery("telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}
	before := dumpRecord(t, mustRecord(t, ledger, "rollback-release"))
	beforeDisk := diskLedgerBytes(t, path)
	beforeRestart := reloadAndDump(t, path, "rollback-release")

	restore := injectSaveFailure(ledger)
	_, err := ledger.ReleaseMedia("rollback-release", time.Now().UTC())
	if err == nil {
		t.Fatal("expected the injected save failure to surface")
	}
	restore()

	after := mustRecord(t, ledger, "rollback-release")
	if dumpRecord(t, after) != before {
		t.Fatal("in-memory record changed despite the failed save")
	}
	if after.Status == StatusCleanupPending || !after.CleanupAfter.IsZero() {
		t.Fatal("a failed release must not leave cleanup state behind")
	}
	if disk := diskLedgerBytes(t, path); disk != beforeDisk {
		t.Fatal("on-disk ledger changed despite the failed save")
	}
	if restart := reloadAndDump(t, path, "rollback-release"); restart != beforeRestart {
		t.Fatal("restart view differs from the pre-failure state")
	}

	// The janitor must not clean media of a record whose release never
	// persisted.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatal("media must survive a failed release")
	}
}

// TestCancelRollsBackWhenPersistenceFails covers the same transactional
// pattern on the cancel path.
func TestCancelRollsBackWhenPersistenceFails(t *testing.T) {
	ledger, path := newRollbackLedger(t)
	task := Task{ID: "rollback-cancel", Kind: KindGet, URL: "https://example.test/r3", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	before := dumpRecord(t, mustRecord(t, ledger, "rollback-cancel"))
	beforeDisk := diskLedgerBytes(t, path)
	beforeRestart := reloadAndDump(t, path, "rollback-cancel")

	restore := injectSaveFailure(ledger)
	_, err := ledger.Cancel("rollback-cancel", time.Now().UTC())
	if err == nil {
		t.Fatal("expected the injected save failure to surface")
	}
	restore()

	if after := dumpRecord(t, mustRecord(t, ledger, "rollback-cancel")); after != before {
		t.Fatal("in-memory record changed despite the failed save")
	}
	if disk := diskLedgerBytes(t, path); disk != beforeDisk {
		t.Fatal("on-disk ledger changed despite the failed save")
	}
	if restart := reloadAndDump(t, path, "rollback-cancel"); restart != beforeRestart {
		t.Fatal("restart view differs from the pre-failure state")
	}
}

// TestPrepareRetryRollsBackWhenPersistenceFails covers the retry path.
func TestPrepareRetryRollsBackWhenPersistenceFails(t *testing.T) {
	ledger, path := newRollbackLedger(t)
	root := filepath.Dir(path)
	artifact := filepath.Join(root, "rollback-retry.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "rollback-retry", Kind: KindGet, URL: "https://example.test/r4", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("rollback-retry", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Now().UTC().Add(time.Hour)
		record.Deliveries = []Delivery{
			{TargetID: "telegram", Required: true, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 1}},
		}
	}); err != nil {
		t.Fatal(err)
	}
	before := dumpRecord(t, mustRecord(t, ledger, "rollback-retry"))
	beforeDisk := diskLedgerBytes(t, path)
	beforeRestart := reloadAndDump(t, path, "rollback-retry")

	restore := injectSaveFailure(ledger)
	_, err := ledger.PrepareRetry("rollback-retry", time.Now().UTC())
	if err == nil {
		t.Fatal("expected the injected save failure to surface")
	}
	restore()

	if after := dumpRecord(t, mustRecord(t, ledger, "rollback-retry")); after != before {
		t.Fatal("in-memory record changed despite the failed save")
	}
	if disk := diskLedgerBytes(t, path); disk != beforeDisk {
		t.Fatal("on-disk ledger changed despite the failed save")
	}
	if restart := reloadAndDump(t, path, "rollback-retry"); restart != beforeRestart {
		t.Fatal("restart view differs from the pre-failure state")
	}
}

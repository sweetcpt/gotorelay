package tasks

import (
	"path/filepath"
	"testing"
)

func TestLedgerUpdateKeepsMemoryConsistentWhenAtomicSaveFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "atomic-1", Kind: KindForward}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "forward", false)); err != nil {
		t.Fatal(err)
	}
	ledger.path = t.TempDir()
	if _, err := ledger.Update(task.ID, func(record *Record) { record.Status = StatusFailed }); err == nil {
		t.Fatal("update unexpectedly saved to directory")
	}
	record, found := ledger.Get(task.ID)
	if !found || record.Status != StatusPending {
		t.Fatalf("memory record after failed save = %#v", record)
	}
}

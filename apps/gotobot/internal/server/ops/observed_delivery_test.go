package ops

import (
	"path/filepath"
	"testing"
	"time"
)

func TestObservedDeliveryFailurePersistsAndSuccessResolvesWithoutDisablingAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if err := store.RecordObservedDelivery("room-a", PlatformBilibili, "uploader-1", false, when); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	failures := reloaded.Failures()
	if len(failures) != 1 || !failures[0].Current || failures[0].ErrorCode != "upload_failed" || failures[0].NotificationStatus != "unknown" || !failures[0].ResolvedAt.IsZero() {
		t.Fatalf("unexpected persisted failure: %+v", failures)
	}
	if len(reloaded.Accounts()) != 0 {
		t.Fatal("observed delivery must not change account or route state")
	}
	if err := reloaded.RecordObservedDelivery("room-a", PlatformBilibili, "uploader-1", true, when.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	after, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	failures = after.Failures()
	if len(failures) != 1 || failures[0].Current || failures[0].ResolvedAt.IsZero() {
		t.Fatalf("success must resolve only the previously observed failure: %+v", failures)
	}
}

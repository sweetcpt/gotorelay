package ops

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeliveryFailureHistoryTreatsLegacyUnresolvedEntriesAsCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	legacy := []byte(`{"schema_version":4,"accounts":{"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":true,"status":"failed"}},"failures":[{"id":"legacy-failure","room_key":"room-a","platform":"bilibili","account_id":"bili-main","account_display_name":"Bili Main","stage":"upload","error_code":"upload_failed","notification_status":"pending","occurred_at":"2026-10-01T12:00:00Z"}]}`)
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	failures := store.Failures()
	if len(failures) != 1 || !failures[0].Current || !failures[0].ResolvedAt.IsZero() {
		t.Fatalf("legacy unresolved failure = %#v, want current=true and no resolved_at", failures)
	}

	resolvedAt := time.Date(2026, 10, 1, 12, 5, 0, 0, time.UTC)
	if err := store.RecordObservedDelivery("room-a", PlatformBilibili, "bili-main", true, resolvedAt); err != nil {
		t.Fatal(err)
	}
	failures = store.Failures()
	if len(failures) != 1 || failures[0].Current || !failures[0].ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("resolved legacy failure = %#v", failures)
	}

	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	failures = reloaded.Failures()
	if len(failures) != 1 || failures[0].Current || !failures[0].ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("reloaded resolved failure = %#v", failures)
	}
}

func TestLegacyFailureWithoutMatchingFailedAccountRemainsHistoryOnly(t *testing.T) {
	tests := []struct {
		name     string
		accounts string
	}{
		{
			name:     "account ready",
			accounts: `"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":true,"status":"ready"}`,
		},
		{
			name:     "account unavailable",
			accounts: `"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":true,"status":"unavailable"}`,
		},
		{
			name:     "account cooling down",
			accounts: `"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":true,"status":"cooling_down"}`,
		},
		{
			name:     "account disabled",
			accounts: `"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":false,"status":"disabled"}`,
		},
		{
			name:     "account needs login",
			accounts: `"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili Main","purpose":"upload","enabled":true,"status":"needs_login"}`,
		},
		{
			name:     "account missing",
			accounts: "",
		},
		{
			name:     "failed account belongs to another platform",
			accounts: `"bili-main":{"id":"bili-main","platform":"acfun","display_name":"AcFun Main","purpose":"upload","enabled":true,"status":"failed"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.json")
			legacy := []byte(`{"schema_version":4,"accounts":{` + tt.accounts + `},"failures":[{"id":"historical","room_key":"room-a","platform":"bilibili","account_id":"bili-main","stage":"upload","error_code":"upload_failed","notification_status":"pending","occurred_at":"2026-09-01T12:00:00Z"}]}`)
			if err := os.WriteFile(path, legacy, 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := NewAccountStore(path)
			if err != nil {
				t.Fatal(err)
			}
			failures := store.Failures()
			if len(failures) != 1 || failures[0].Current {
				t.Fatalf("legacy history must not be promoted without matching failed account: %+v", failures)
			}
		})
	}
}

func TestLegacyFixedUploadFailureIsMarkedCurrentUntilRecovery(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	if err := store.RecordFixedUploadFailure("room-a", PlatformBilibili, "bili-main", "upload", "upload_failed", now); err != nil {
		t.Fatal(err)
	}
	failures := store.Failures()
	if len(failures) != 1 || !failures[0].Current {
		t.Fatalf("fixed upload failure = %#v, want current=true", failures)
	}

	recoveredAt := now.Add(time.Minute)
	if _, err := store.RecoverAccount("bili-main", recoveredAt); err != nil {
		t.Fatal(err)
	}
	failures = store.Failures()
	if len(failures) != 1 || failures[0].Current || !failures[0].ResolvedAt.Equal(recoveredAt) {
		t.Fatalf("failure after recovery = %#v", failures)
	}
}

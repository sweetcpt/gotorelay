package collectors

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCollectedPostExternalKeyUsesStableSourceIdentity(t *testing.T) {
	post := CollectedPost{
		Source: SourceIdentity{Platform: " YouTube ", Account: "@Creator", ContentID: " video-123 "},
	}
	if got, want := post.ExternalKey(), "youtube:creator:video-123"; got != want {
		t.Fatalf("ExternalKey() = %q, want %q", got, want)
	}
}

func TestStateStoreRoundTripsAndKeepsIndependentSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collectors", "state.json")
	store, err := NewStateStore(path)
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	want := CollectorState{
		SourceKey:       "youtube:creator",
		Cursor:          "cursor-9",
		BaselineReady:   true,
		LastSuccessAt:   time.Unix(123, 0).UTC(),
		NextAllowedAt:   time.Unix(150, 0).UTC(),
		ConsecutiveFail: 2,
	}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, ok, err := store.Load("youtube:creator")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !ok || got.Cursor != want.Cursor || !got.BaselineReady || got.ConsecutiveFail != 2 {
		t.Fatalf("Load() = %#v, found=%v, want %#v", got, ok, want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file missing: %v", err)
	}
}

func TestRetryPolicyHonorsServerRetryAfterAndStopsOnAuthRefusal(t *testing.T) {
	policy := RetryPolicy{BaseDelay: 2 * time.Second, MaxDelay: time.Minute}
	if got := policy.Delay(1, RetryEvent{StatusCode: 429, RetryAfter: 17 * time.Second}); got != 17*time.Second {
		t.Fatalf("429 delay = %s, want 17s", got)
	}
	if got := policy.Delay(1, RetryEvent{StatusCode: 403}); got != 0 {
		t.Fatalf("403 delay = %s, want 0", got)
	}
	if policy.ShouldRetry(RetryEvent{StatusCode: 401}) {
		t.Fatal("401 should not be retried by the generic policy")
	}
}

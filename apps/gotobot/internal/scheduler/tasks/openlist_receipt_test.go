package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenListReceiptStrengthRequiresReliableEvidence(t *testing.T) {
	base := Delivery{Platform: PlatformOpenList, ExternalID: "/archive/clip.mp4", ReceiptVerifiedAt: time.Now().UTC()}
	cases := []struct {
		state string
		want  string
		ok    bool
	}{
		{state: "verified:hash:sha256", want: "hash", ok: true},
		{state: "verified", want: "hash", ok: true},
		{state: "verified:range_sample", want: "range_sample", ok: true},
		{state: "verified:size_only", want: "size_only", ok: false},
		{state: "", want: "unverified", ok: false},
	}
	for _, tc := range cases {
		d := base
		d.RemoteState = tc.state
		if got := d.OpenListReceiptStrength(); got != tc.want {
			t.Errorf("state %q strength = %q, want %q", tc.state, got, tc.want)
		}
		if got := d.VerifiedOpenListReceipt(); got != tc.ok {
			t.Errorf("state %q verified = %v, want %v", tc.state, got, tc.ok)
		}
	}
}

func TestSizeOnlyOpenListReceiptCannotAuthorizeMediaDeletion(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	bytes := []byte("retained recording bytes")
	sum := sha256.Sum256(bytes)

	makeRecord := func(id, state string) Record {
		media := filepath.Join(root, id+".mp4")
		if err := os.WriteFile(media, bytes, 0o600); err != nil {
			t.Fatal(err)
		}
		return Record{
			ID: id, Status: StatusDone, ManagedByTGBot: true,
			ArtifactPaths: []string{media},
			Artifacts: []ArtifactRef{{
				ID: "a-" + id, Path: media, Owner: SourceOwnedByTGBot, State: ArtifactRetained,
				SizeBytes: int64(len(bytes)), SHA256: hex.EncodeToString(sum[:]), DeletePolicy: DeleteAfterRetention,
				CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-3 * time.Hour),
			}},
			CleanupAfter: now.Add(-time.Minute),
			CreatedAt:    now.Add(-3 * time.Hour), UpdatedAt: now.Add(-time.Hour),
			Task: Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Status: StatusDone, CreatedAt: now, UpdatedAt: now},
			Deliveries: []Delivery{{
				TargetID: "ol:target", Platform: PlatformOpenList, Required: true, Status: DeliveryDone,
				ExternalID: "/archive/" + id + ".mp4", RemoteState: state, ReceiptVerifiedAt: now.Add(-2 * time.Hour),
			}},
		}
	}
	weak := makeRecord("weak", "verified:size_only")
	strong := makeRecord("strong", "verified:hash:md5")
	for _, record := range []Record{weak, strong} {
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(root, weak.ID+".mp4")); os.IsNotExist(statErr) {
		t.Fatal("size-only receipt deleted the local media")
	}
	gotWeak, _ := ledger.Get(weak.ID)
	if gotWeak.Status == StatusCleaned {
		t.Fatal("size-only receipt was treated as cleanup evidence")
	}
	gotStrong, _ := ledger.Get(strong.ID)
	if gotStrong.Status != StatusCleaned {
		t.Fatalf("hash-verified OpenList receipt should allow cleanup, status=%s", gotStrong.Status)
	}
}

package tasks

import (
	"path/filepath"
	"testing"
	"time"
)

func TestBilibiliCleanupRequiresArchiveReceipt(t *testing.T) {
	d := Delivery{Platform: PlatformBilibili, Required: true, Status: DeliveryDone}
	if d.settledForCleanup() {
		t.Fatal("legacy done without receipt released media")
	}
	d.ExternalID = "BV1234567890"
	d.ExternalURL = "https://www.bilibili.com/video/" + d.ExternalID
	d.RemoteState = "-1"
	if d.settledForCleanup() {
		t.Fatal("unverified BV released media")
	}
	d.ReceiptVerifiedAt = time.Now()
	if !d.settledForCleanup() {
		t.Fatal("verified archive held media")
	}
	d.Status = DeliveryUncertain
	if d.settledForCleanup() {
		t.Fatal("uncertain receipt released media")
	}
}

func TestBilibiliReceiptConsistencyAndPublicationState(t *testing.T) {
	now := time.Now().UTC()
	legacy := Record{
		ID: "legacy-bili", Status: StatusDone,
		Deliveries: []Delivery{{
			TargetID: "bili:main", Platform: PlatformBilibili, Required: true,
			Status: DeliveryDone, ExternalID: "BV1234567890",
		}},
	}
	if legacy.RequiredDeliveriesComplete() {
		t.Fatal("legacy Bilibili done without verified receipt must not satisfy RequiredDeliveriesComplete")
	}
	if legacy.SuccessfulDeliveryCount() != 0 {
		t.Fatalf("SuccessfulDeliveryCount = %d, want 0", legacy.SuccessfulDeliveryCount())
	}
	if got := legacy.Deliveries[0].BilibiliPublicationState(); got != "unverified" {
		t.Fatalf("BilibiliPublicationState = %q, want unverified", got)
	}

	reviewing := legacy.Deliveries[0]
	reviewing.ExternalURL = "https://www.bilibili.com/video/" + reviewing.ExternalID
	reviewing.RemoteState = "-1"
	reviewing.ReceiptVerifiedAt = now
	if got := reviewing.BilibiliPublicationState(); got != "reviewing" {
		t.Fatalf("BilibiliPublicationState = %q, want reviewing", got)
	}
	rec := Record{ID: "rev-bili", Status: StatusDone, Deliveries: []Delivery{reviewing}}
	if !rec.RequiredDeliveriesComplete() || rec.SuccessfulDeliveryCount() != 1 {
		t.Fatalf("verified reviewing Bilibili receipt should count as complete/successful: %#v", rec)
	}

	published := reviewing
	published.RemoteState = "0"
	if got := published.BilibiliPublicationState(); got != "published" {
		t.Fatalf("BilibiliPublicationState = %q, want published", got)
	}
}

func TestPendingCollectionBlocksLedgerPrune(t *testing.T) {
	dir := t.TempDir()
	ledger, err := NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-60 * 24 * time.Hour)
	rec := Record{
		ID: "old-pending-col", Status: StatusCleaned,
		CreatedAt: old, UpdatedAt: old,
		Task: Task{ID: "old-pending-col", Kind: KindForward, Status: StatusCleaned, CreatedAt: old, UpdatedAt: old},
		Deliveries: []Delivery{{
			TargetID: "bili:main", Platform: PlatformBilibili, Status: DeliveryDone,
			ExternalID: "BV1234567890", ExternalURL: "https://www.bilibili.com/video/BV1234567890",
			RemoteState: "0", ReceiptVerifiedAt: old, SeasonID: "9000011", CollectionStatus: "RETRY",
		}},
	}
	if _, _, err := ledger.CreateOrGet(rec); err != nil {
		t.Fatal(err)
	}
	pruned, err := ledger.Prune(time.Now().UTC(), PrunePolicy{Retention: 24 * time.Hour, MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pruned.ByAge != 0 || pruned.ByMaxCount != 0 {
		t.Fatalf("unfinished collection task was pruned: %#v", pruned)
	}
	if _, ok := ledger.Get(rec.ID); !ok {
		t.Fatal("unfinished collection record missing after prune")
	}
}

func TestLongTermBusinessHistorySurvivesLedgerPrune(t *testing.T) {
	dir := t.TempDir()
	ledger, err := NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-90 * 24 * time.Hour)
	cases := []Record{
		{
			ID: "legacy-bili-unverified", Status: StatusCleaned, ManagedByTGBot: true,
			CreatedAt: old, UpdatedAt: old,
			Task: Task{ID: "legacy-bili-unverified", Kind: KindForward, Status: StatusCleaned, CreatedAt: old, UpdatedAt: old},
			Deliveries: []Delivery{{
				TargetID: "bili:main", Platform: PlatformBilibili, Status: DeliveryDone,
				ExternalID: "BV1xx411c7mD", Attempts: 1, UpdatedAt: old,
			}},
		},
		{
			ID: "manual-collection", Status: StatusCleaned, ManagedByTGBot: true,
			CreatedAt: old, UpdatedAt: old,
			Task: Task{ID: "manual-collection", Kind: KindForward, Status: StatusCleaned, CreatedAt: old, UpdatedAt: old},
			Deliveries: []Delivery{{
				TargetID: "bili:main", Platform: PlatformBilibili, Status: DeliveryDone,
				ExternalID: "BV1xx411c7mE", ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mE",
				RemoteState: "0", ReceiptVerifiedAt: old, SeasonID: "9000011", CollectionStatus: "MANUAL",
			}},
		},
		{
			ID: "tiktok-missing-bvid", Status: StatusCleaned, ManagedByTGBot: true,
			CreatedAt: old, UpdatedAt: old,
			Task: Task{
				ID: "tiktok-missing-bvid", Kind: KindForward, Status: StatusCleaned,
				ProducerID: "legacy-tiktok-sqlite", ExternalKey: "tiktok:acc:123",
				Source: RouteSource{Site: "tiktok", Account: "acc", ContentID: "123"},
				CreatedAt: old, UpdatedAt: old,
			},
			Deliveries: []Delivery{{
				TargetID: "bili:legacy", Platform: PlatformBilibili, Status: DeliveryUncertain,
			}},
		},
	}
	for _, rec := range cases {
		if _, _, err := ledger.CreateOrGet(rec); err != nil {
			t.Fatalf("CreateOrGet %s: %v", rec.ID, err)
		}
	}
	pruned, err := ledger.Prune(time.Now().UTC(), PrunePolicy{Retention: 24 * time.Hour, MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pruned.ByAge != 0 || pruned.ByMaxCount != 0 {
		t.Fatalf("long-term business history was pruned: %#v", pruned)
	}
	for _, rec := range cases {
		if _, ok := ledger.Get(rec.ID); !ok {
			t.Fatalf("record %s missing after prune", rec.ID)
		}
	}
}

package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func legacyForwardFixture(id string) Task {
	return Task{
		ID: id, Kind: KindForward, Text: "recording caption",
		Target: Target{Kind: PeerChannel, ID: 42},
		Source: RouteSource{Site: "showroom", Account: "JOY_ROOM", ContentID: "AbC123"},
	}
}

func TestLegacyForwardSourceSurvivesOldIDAndRestart(t *testing.T) {
	for _, status := range []Status{StatusPending, StatusUploading, StatusDone, StatusFailed, StatusCleaned} {
		for _, mode := range []string{"ledger", "accept"} {
			t.Run(string(status)+"/"+mode, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "ledger.json")
				ledger, err := NewLedger(path)
				if err != nil {
					t.Fatal(err)
				}
				first := RecordForTask(legacyForwardFixture("old-random-id"), "forward", false)
				first.Status = status
				if status == StatusFailed {
					first.Deliveries[0].Status = DeliveryUncertain
				}
				if status == StatusDone || status == StatusCleaned {
					// Historical completion flags have no target receipt. They
					// must still reserve the key without fabricating success.
					first.Deliveries[0].Status = DeliveryDone
				}
				if _, _, err := ledger.CreateOrGet(first); err != nil {
					t.Fatal(err)
				}
				ledger, err = NewLedger(path)
				if err != nil {
					t.Fatal(err)
				}
				next := legacyForwardFixture("source-forward-stable-id")
				next.Source.Account = "joy_room"
				calls := 0
				var got Record
				var existing bool
				if mode == "accept" {
					got, existing, err = ledger.CreateOrGetAndAccept(RecordForTask(next, "forward", false), func(Task) error {
						calls++
						return nil
					})
				} else {
					got, existing, err = ledger.CreateOrGet(RecordForTask(next, "forward", false))
				}
				if err != nil || !existing || got.ID != first.ID || calls != 0 || len(ledger.Records()) != 1 {
					t.Fatalf("historical receipt was not reused: id=%q existing=%t accepted=%d err=%v", got.ID, existing, calls, err)
				}
				if status == StatusDone || status == StatusCleaned {
					if got.UncertainDeliveryCount() != 1 || got.SuccessfulDeliveryCount() != 0 || got.RequiredDeliveriesComplete() {
						t.Fatalf("a historical completion flag was promoted to a receipt: %#v", got.Deliveries)
					}
				}
			})
		}
	}
}

func TestLegacyForwardRejectsChangedPayload(t *testing.T) {
	for name, mutate := range map[string]func(*Task){
		"text":           func(t *Task) { t.Text = "changed caption" },
		"media":          func(t *Task) { t.MediaPaths = []string{"new-recording.mp4"} },
		"target":         func(t *Task) { t.Target.ID = 43 },
		"same-id-source": func(t *Task) { t.ID = "first"; t.Source.ContentID = "other-recording" },
	} {
		t.Run(name, func(t *testing.T) {
			ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			first := legacyForwardFixture("first")
			if _, _, err := ledger.CreateOrGet(RecordForTask(first, "forward", false)); err != nil {
				t.Fatal(err)
			}
			next := first
			next.ID = "new-stable-id"
			mutate(&next)
			if _, _, err := ledger.CreateOrGet(RecordForTask(next, "forward", false)); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatalf("changed payload must conflict, got %v", err)
			}
			if len(ledger.Records()) != 1 {
				t.Fatal("conflicting payload created another task")
			}
		})
	}
}

func TestLegacyForwardSourceIdentityPreservesContentCase(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := legacyForwardFixture("uppercase-content")
	if _, _, err := ledger.CreateOrGet(RecordForTask(first, "forward", false)); err != nil {
		t.Fatal(err)
	}
	next := first
	next.ID = "lowercase-content"
	next.Source.ContentID = "abc123"
	if _, existing, err := ledger.CreateOrGet(RecordForTask(next, "forward", false)); err != nil || existing {
		t.Fatalf("case-sensitive content IDs conflated: existing=%t err=%v", existing, err)
	}
}

func TestLegacyForwardAmbiguousHistoryFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	first := RecordForTask(legacyForwardFixture("old-a"), "forward", false)
	second := RecordForTask(legacyForwardFixture("old-b"), "forward", false)
	// Simulate history that predates source deduplication.
	first.RequestFingerprint, second.RequestFingerprint = "", ""
	data, err := json.Marshal([]Record{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, _, err = ledger.CreateOrGetAndAccept(RecordForTask(legacyForwardFixture("new-id"), "forward", false), func(Task) error {
		calls++
		return nil
	})
	if !errors.Is(err, ErrIdempotencyConflict) || calls != 0 || len(ledger.Records()) != 2 {
		t.Fatalf("ambiguous history was accepted: calls=%d err=%v", calls, err)
	}
}

func TestLegacyForwardConcurrentSourceReservations(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			_, _, err := ledger.CreateOrGet(RecordForTask(legacyForwardFixture(fmt.Sprintf("request-%d", id)), "forward", false))
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(ledger.Records()); got != 1 {
		t.Fatalf("created %d tasks for one source", got)
	}
}

func TestProducerKeyRemainsReservedAfterCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	first := Task{
		ID: "first", Kind: KindGet, URL: "https://example.invalid/recording",
		ProducerID: "recorder", ExternalKey: "recording-1", PayloadClass: PayloadURL,
		Target: Target{Kind: PeerChannel, ID: 42},
	}
	if _, _, err := ledger.CreateOrGet(RecordForTask(first, "api-v1", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(first.ID, func(r *Record) {
		r.Status = StatusCleaned
		for i := range r.Deliveries {
			r.Deliveries[i].Status = DeliveryDone
			r.Deliveries[i].Attempts = 1
			r.Deliveries[i].UpdatedAt = time.Now().UTC()
		}
	}); err != nil {
		t.Fatal(err)
	}
	ledger, err = NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	next := first
	next.ID = "retry-after-response-loss"
	calls := 0
	got, existing, err := ledger.CreateOrGetAndAccept(RecordForTask(next, "api-v1", true), func(Task) error { calls++; return nil })
	if err != nil || !existing || got.ID != first.ID || calls != 0 {
		t.Fatalf("cleaned producer key was reused: id=%q existing=%t calls=%d err=%v", got.ID, existing, calls, err)
	}
	next.URL = "https://example.invalid/different-recording"
	if _, _, err := ledger.CreateOrGet(RecordForTask(next, "api-v1", true)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("cleaned producer key changed payload without conflict: %v", err)
	}
}

package tasks

import (
	"path/filepath"
	"testing"
	"time"
)

func TestExternalDispositionRequiresSettledTargetsAndSuccess(t *testing.T) {
	now := time.Now().UTC()
	for _, tt := range []struct {
		name       string
		deliveries []Delivery
		queue      QueueState
		want       SourceDisposition
	}{
		{"success", []Delivery{successDelivery("telegram", true)}, "", DispositionCallerMayDelete},
		{"bare done", []Delivery{{Required: true, Status: DeliveryDone}}, "", DispositionRetain},
		{"bare success", []Delivery{{Required: true, Status: DeliverySuccess}}, "", DispositionRetain},
		{"optional skipped", []Delivery{successDelivery("telegram", true), {Status: DeliverySkipped}}, "", DispositionRetain},
		{"optional unknown status", []Delivery{successDelivery("telegram", true), {Status: DeliveryStatus("unknown")}}, "", DispositionRetain},
		{"all unselected", []Delivery{{Status: DeliveryUnselected}}, "", DispositionRetain},
		{"optional explicitly abandoned", []Delivery{successDelivery("telegram", true), {Status: DeliverySkipped, Abandon: &DeliveryAbandon{At: now, By: "operator", Reason: "approved release"}}}, "", DispositionCallerMayDelete},
		{"active worker", []Delivery{successDelivery("telegram", true)}, QueueRunning, DispositionRetryLater},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.mp4")
			record := RecordForTask(Task{
				ID: "external-disposition", Kind: KindForward, Status: StatusDone,
				MediaPaths: []string{path}, SourceOwnership: SourceOwnedExternal,
				Target:     Target{Kind: PeerChannel, ID: 1},
				Deliveries: tt.deliveries,
			}, "api-v1", false)
			record.Status = StatusDone
			record.Deliveries = tt.deliveries
			record.ArtifactPaths = []string{path}
			record.Queue.State = tt.queue
			// Public disposition is calculated from the normalized ledger record.
			// Do not bypass that boundary by replacing its delivery snapshot above.
			record = normalizeRecord(record)
			if got := record.SourceDisposition(now); got != tt.want {
				t.Fatalf("disposition = %q, want %q", got, tt.want)
			}
		})
	}
}

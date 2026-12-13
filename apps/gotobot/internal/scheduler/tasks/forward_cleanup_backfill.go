package tasks

import (
	"os"
)

// ForwardCleanupBackfillStat is the read-only result of scanning the ledger for
// collector forwards that predate the completion-time cleanup deadline rule.
type ForwardCleanupBackfillStat struct {
	// Count is the number of records that the new rule would have scheduled.
	Count int
	// Bytes is the total on-disk size of the artifacts those records still
	// reference. Files that no longer exist contribute zero bytes but the
	// record is still counted.
	Bytes int64
	// SharedCount is the number of records that meet the completion-time rule
	// but are still referenced by another live record. They are reported
	// separately because the artifact is only temporarily unreclaimable: once
	// the other reference is released the existing deadline can reclaim it.
	// They are never scheduled by this dry-run.
	SharedCount int
	// SharedBytes is the on-disk size still held by those shared artifacts.
	SharedBytes int64
}

// ScanForwardCleanupBackfillCandidates performs a dry-run over the persisted
// ledger: it counts bot-owned collector forwards whose deliveries are fully and
// successfully settled but whose records still carry no cleanup deadline, and
// sums the bytes of the artifacts they still reference.
//
// It is deliberately read-only. Historical records are never back-filled with a
// deadline and files are never deleted; a caller must only report the result.
func (l *Ledger) ScanForwardCleanupBackfillCandidates() ForwardCleanupBackfillStat {
	var stat ForwardCleanupBackfillStat
	if l == nil {
		return stat
	}
	l.mu.RLock()
	snapshot := make(map[string]Record, len(l.records))
	for id, record := range l.records {
		snapshot[id] = cloneRecord(record)
	}
	l.mu.RUnlock()

	for _, record := range snapshot {
		record = normalizeRecord(record)
		if record.Task.Kind != KindForward {
			continue
		}
		if !record.ManagedByTGBot || record.EffectiveSourceOwnership() != SourceOwnedByTGBot {
			continue
		}
		if record.Status != StatusDone || !record.CleanupAfter.IsZero() {
			continue
		}
		if len(record.ArtifactPaths) == 0 {
			continue
		}
		if !record.DeliveriesSettledForManagedCleanup() {
			continue
		}
		size := forwardCleanupArtifactBytes(record.ArtifactPaths)
		if _, referenced := sharedPathInRecords(snapshot, record.ID, record.ArtifactPaths); referenced {
			stat.SharedCount++
			stat.SharedBytes += size
			continue
		}
		stat.Count++
		stat.Bytes += size
	}
	return stat
}

func forwardCleanupArtifactBytes(paths []string) int64 {
	var total int64
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total
}

package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/media"
)

// Janitor is an in-process cleanup loop; it does not add another service.
type Janitor struct {
	ledger       *Ledger
	cleanupRoots []string
	every        time.Duration
	prune        PrunePolicy
	// remove is a test seam. Production always uses the fingerprinted,
	// descriptor-relative remover; a test substitute must delegate to it.
	remove func(cleanupRoot string, paths []string, protected []string) error
}

func NewJanitor(ledger *Ledger, cleanupRoot string, every time.Duration) *Janitor {
	return NewJanitorWithRoots(ledger, []string{cleanupRoot}, every)
}

// NewJanitorWithRoots allows cleanup only inside the explicitly listed
// bot-managed directories. The most specific containing root is selected for
// each artifact; a common parent is never inferred or widened automatically.
func NewJanitorWithRoots(ledger *Ledger, cleanupRoots []string, every time.Duration) *Janitor {
	if every <= 0 {
		every = 5 * time.Minute
	}
	roots := make([]string, 0, len(cleanupRoots))
	seen := make(map[string]struct{}, len(cleanupRoots))
	for _, root := range cleanupRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		clean, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}
	return &Janitor{ledger: ledger, cleanupRoots: roots, every: every}
}

// SetPrunePolicy bounds how much terminal task history the janitor keeps. A zero
// policy leaves pruning disabled.
func (j *Janitor) SetPrunePolicy(policy PrunePolicy) {
	if j == nil {
		return
	}
	j.prune = policy
}

// cleanupRetryDelays is the bounded backoff ladder used after a failed artifact
// removal. The final entry is the steady-state delay, so an artifact that can
// never be deleted is retried hourly instead of on every janitor tick.
var cleanupRetryDelays = []time.Duration{
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
	time.Hour,
}

func cleanupRetryDelay(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > len(cleanupRetryDelays) {
		attempts = len(cleanupRetryDelays)
	}
	return cleanupRetryDelays[attempts-1]
}

func (j *Janitor) Run(ctx context.Context) {
	if j == nil || j.ledger == nil {
		return
	}
	_ = j.ExpireDueRecordings(time.Now().UTC())
	_ = j.CleanExpired(time.Now().UTC())
	_ = j.EnforceTempCap(time.Now().UTC(), DefaultMaxTempBytes)
	_ = j.Prune(time.Now().UTC())
	ticker := time.NewTicker(j.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			// Expiry first: settling a recording whose retention window has
			// closed moves it to a terminal state, which is exactly what makes
			// it eligible for the cleanup and prune passes that follow.
			_ = j.ExpireDueRecordings(now.UTC())
			_ = j.CleanExpired(now.UTC())
			_ = j.EnforceTempCap(now.UTC(), DefaultMaxTempBytes)
			_ = j.Prune(now.UTC())
		}
	}
}

// DefaultMaxTempBytes caps the managed temp directory at 3 GiB; when exceeded,
// already-delivered bot-owned records are reclaimed oldest-first without
// touching active, queued, uncertain, or failed records.
const DefaultMaxTempBytes = int64(3) * 1024 * 1024 * 1024

// EnforceTempCap evicts settled, bot-owned artifacts oldest-first while the
// first cleanup root (temp dir) exceeds maxBytes.
func (j *Janitor) EnforceTempCap(now time.Time, maxBytes int64) error {
	if j == nil || j.ledger == nil || maxBytes <= 0 || len(j.cleanupRoots) == 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	root := j.cleanupRoots[0]
	total := dirSizeBytes(root)
	if total <= maxBytes {
		return nil
	}
	records := j.ledger.Records()
	var candidates []Record
	for _, r := range records {
		if r.Status != StatusDone || !r.ManagedByTGBot || r.EffectiveSourceOwnership() != SourceOwnedByTGBot {
			continue
		}
		if len(r.ArtifactPaths) == 0 || !r.DeliveriesSettledForManagedCleanup() {
			continue
		}
		if !pathWithinRoot(r.ArtifactPaths[0], root) {
			continue
		}
		candidates = append(candidates, r)
	}
	// Evict oldest settled tasks first (by CleanupAfter, then UpdatedAt).
	for i := 0; i < len(candidates); i++ {
		for k := i + 1; k < len(candidates); k++ {
			ti := candidates[i].CleanupAfter
			if ti.IsZero() {
				ti = candidates[i].UpdatedAt
			}
			tk := candidates[k].CleanupAfter
			if tk.IsZero() {
				tk = candidates[k].UpdatedAt
			}
			if tk.Before(ti) {
				candidates[i], candidates[k] = candidates[k], candidates[i]
			}
		}
	}
	var failures []error
	for _, r := range candidates {
		if total <= maxBytes {
			break
		}
		var freed int64
		for _, p := range r.ArtifactPaths {
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				freed += info.Size()
			}
		}
		r.CleanupAfter = now
		failures = append(failures, j.cleanPage(now, []Record{r})...)
		total -= freed
	}
	return errors.Join(failures...)
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func pathWithinRoot(path, root string) bool {
	absPath, err1 := filepath.Abs(filepath.Clean(path))
	absRoot, err2 := filepath.Abs(filepath.Clean(root))
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absPath)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ExpireDueRecordings settles every recording whose retention window has
// closed, which is what lets an optional delivery that was never claimed end in
// a defined terminal state instead of waiting forever.
//
// This is the only periodic entry point for retention expiry. A failure on one
// recording must not stop the others, so the errors are joined and returned
// after the whole pass.
func (j *Janitor) ExpireDueRecordings(now time.Time) error {
	if j == nil || j.ledger == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var failures []error
	if runtime := j.ledger.sqliteRuntime(); runtime != nil {
		after := ""
		for {
			ids, err := runtime.RecordingPage(after)
			if err != nil {
				return errors.Join(append(failures, err)...)
			}
			if len(ids) == 0 {
				return errors.Join(failures...)
			}
			for _, id := range ids {
				after = id
				record, ok, err := runtime.GetRuntimeRecord(id)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				if !ok || record.P3 == nil || record.P3.RetentionUntil.IsZero() || record.P3.RetentionUntil.After(now) {
					continue
				}
				if _, err := j.ledger.ExpireRecordingDeliveries(id, now); err != nil {
					failures = append(failures, fmt.Errorf("expire recording %s: %w", id, err))
				}
			}
		}
	}
	for _, record := range j.ledger.Records() {
		if record.P3 == nil {
			continue
		}
		if record.P3.RetentionUntil.IsZero() || record.P3.RetentionUntil.After(now) {
			continue
		}
		if record.Status == StatusCleaned {
			continue
		}
		if _, err := j.ledger.ExpireRecordingDeliveries(record.ID, now); err != nil {
			failures = append(failures, fmt.Errorf("expire recording %s: %w", record.ID, err))
		}
	}
	return errors.Join(failures...)
}

// Prune bounds the ledger's terminal history. It is a no-op when no policy has
// been configured, so an unconfigured janitor keeps every record.
func (j *Janitor) Prune(now time.Time) error {
	if j == nil || j.ledger == nil {
		return nil
	}
	if j.prune.Retention <= 0 && j.prune.MaxRecords <= 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	result, err := j.ledger.Prune(now, j.prune)
	if err != nil {
		return err
	}
	if result.ByAge > 0 || result.ByMaxCount > 0 {
		log.Printf("task ledger pruned: by_age=%d by_max_records=%d", result.ByAge, result.ByMaxCount)
	}
	return nil
}

const cleanupPageSize = 128

func (j *Janitor) CleanExpired(now time.Time) error {
	if j == nil || j.ledger == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var failures []error
	var after time.Time
	var afterID string
	for {
		records, err := j.ledger.cleanupCandidates(now, after, afterID)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		failures = append(failures, j.cleanPage(now, records)...)
		if j.ledger.sqliteRuntime() == nil || len(records) < cleanupPageSize {
			return errors.Join(failures...)
		}
		last := records[len(records)-1]
		after, afterID = last.CleanupAfter, last.ID
	}
}

func (j *Janitor) cleanPage(now time.Time, records []Record) []error {
	var failures []error
	for _, record := range records {
		if !eligibleForCleanup(record, now) {
			continue
		}
		// A file can be referenced by more than one record (a producer retry
		// reusing the same media, or a /tag item shared between tasks). It is
		// only disposable once every record that names it is finished with it.
		if shared := j.sharedArtifact(record); shared != "" {
			log.Printf("task artifact still referenced by another record; keeping record=%s file=%s", record.ID, filepath.Base(shared))
			continue
		}
		// BeginCleanup is the atomic mutex point between "establish a
		// reference" and "approve deletion": eligibility and the absence of
		// live cross-record references are re-validated inside the ledger
		// lock, together with the transition to the deleting state. A
		// reference created after the snapshot above therefore either lands
		// before the transition (this call reports began=false) or is refused
		// by the ledger write paths after it.
		claimed, began, err := j.ledger.beginCleanupRecord(record.ID, now)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !began {
			continue
		}
		// The transaction-authorized record, never the earlier candidate
		// snapshot, supplies paths and fingerprints for the actual removal.
		record = claimed
		attempt := record.CleanupAttempts + 1

		var protected []string
		var protectionErr error
		if runtime := j.ledger.sqliteRuntime(); runtime != nil {
			// Stream references again before removal. The durable claim prevents
			// new overlapping references from being written until cleanup finishes.
			var shared bool
			_, shared, protectionErr = runtime.RuntimeArtifactSharedWithLiveRecord(record.ID, record.ArtifactPaths)
			if protectionErr == nil && shared {
				protectionErr = errors.New("artifact is still referenced by another task")
			}
		} else {
			protected = j.protectedArtifactPaths(record.ID)
		}

		var removeErr error
		if protectionErr != nil {
			removeErr = protectionErr
		} else {
			var fpErr error
			removeErr, fpErr = j.removeRecordArtifacts(record, protected)
			if fpErr != nil {
				j.quarantineOnFingerprintMismatch(record, attempt, now, fpErr)
				failures = append(failures, fpErr)
				continue
			}
		}

		if removeErr != nil {
			// A failed removal stays retryable: the record keeps its
			// cleanup_pending status and only waits out a bounded backoff
			// before the next attempt. It is never promoted to a terminal
			// state, so a transient error cannot leak the artifact forever.
			_, updateErr := j.ledger.finishCleanupRecord(record, func(current *Record) {
				current.Status = StatusCleanupPending
				current.Error = "cleanup failed: " + removeErr.Error()
				current.CleanupAttempts = attempt
				current.NextCleanupAt = now.Add(cleanupRetryDelay(attempt))
				current.TransitionArtifacts(record.ArtifactPaths, ArtifactRetained, "cleanup_failed", removeErr.Error(), now)
				for index := range current.Artifacts {
					if current.Artifacts[index].State == ArtifactRetained {
						current.Artifacts[index].LastError = "cleanup_failed"
					}
				}
			})
			failures = append(failures, removeErr)
			if updateErr != nil {
				failures = append(failures, updateErr)
			}
			continue
		}
		// The finalize must not claim "cleaned" if the delivery picture
		// changed while the files were being removed: an outcome that went
		// uncertain mid-removal needs human review, not a terminal state.
		finalized := true
		if _, err := j.ledger.finishCleanupRecord(record, func(current *Record) {
			if current.UncertainDeliveryCount() > 0 || current.PendingDeliveryCount() > 0 {
				finalized = false
				current.Error = "cleanup removed files while a delivery outcome changed; manual review required"
				return
			}
			current.Status = StatusCleaned
			current.Error = ""
			current.NextCleanupAt = time.Time{}
			current.TransitionArtifacts(record.ArtifactPaths, ArtifactDeleted, "cleanup_completed", "retention_expired", now)
		}); err != nil {
			failures = append(failures, err)
		}
		if !finalized {
			log.Printf("task cleanup finished with unsettled delivery outcomes; record kept open for review record=%s", record.ID)
			failures = append(failures, fmt.Errorf("cleanup of %s finished while a delivery outcome was unsettled", record.ID))
		}
	}
	return failures
}

// removeRecordArtifacts validates every artifact against an explicit root
// before deleting anything, then removes each root group with the existing
// descriptor-relative and fingerprint checks. This supports separate temp and
// collector-media trees without widening cleanup to their common parent.
func (j *Janitor) removeRecordArtifacts(record Record, protected []string) (error, error) {
	type cleanupGroup struct {
		root  string
		paths []string
	}
	groups := make([]cleanupGroup, 0, len(j.cleanupRoots))
	groupIndex := make(map[string]int, len(j.cleanupRoots))
	for _, path := range record.ArtifactPaths {
		root, err := j.cleanupRootForPath(path)
		if err != nil {
			return err, nil
		}
		index, ok := groupIndex[root]
		if !ok {
			index = len(groups)
			groupIndex[root] = index
			groups = append(groups, cleanupGroup{root: root})
		}
		groups[index].paths = append(groups[index].paths, path)
	}
	for _, group := range groups {
		if j.remove != nil {
			if err := verifyArtifactFingerprints(record.Artifacts); err != nil {
				return nil, err
			}
			if err := j.remove(group.root, group.paths, protected); err != nil {
				return err, nil
			}
			continue
		}
		removeErr, fpErr := removeArtifactsWithFingerprints(group.root, group.paths, protected, record.Artifacts)
		if fpErr != nil {
			return nil, fpErr
		}
		if removeErr != nil {
			return removeErr, nil
		}
	}
	return nil, nil
}

func (j *Janitor) cleanupRootForPath(path string) (string, error) {
	bestRoot := ""
	bestLength := -1
	var lastErr error
	for _, root := range j.cleanupRoots {
		if err := validateArtifactPath(root, path); err != nil {
			lastErr = err
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			lastErr = err
			continue
		}
		if len(abs) > bestLength {
			bestRoot, bestLength = root, len(abs)
		}
	}
	if bestRoot != "" {
		return bestRoot, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("no configured cleanup root contains the artifact")
}

// WakeUnsafeRootRetries resets only cleanup backoff entries that failed because
// the previous allowlist did not include their artifact directory. Every path
// must now resolve under an explicit root, carry a SHA-256 fingerprint that
// still matches, and remain eligible under the normal delivery/ownership gates.
// It does not remove files; CleanExpired performs the ordinary guarded cleanup.
func (j *Janitor) WakeUnsafeRootRetries(now time.Time) (int, error) {
	if j == nil || j.ledger == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	const unsafeRootErrorPrefix = "cleanup failed: unsafe artifact path:"
	woken := 0
	for _, record := range j.ledger.Records() {
		eligibilityRecord := record
		eligibilityRecord.NextCleanupAt = time.Time{}
		if record.Status != StatusCleanupPending || record.NextCleanupAt.IsZero() || !record.NextCleanupAt.After(now) ||
			!strings.HasPrefix(record.Error, unsafeRootErrorPrefix) || !eligibleForCleanup(eligibilityRecord, now) {
			continue
		}
		verified := len(record.ArtifactPaths) > 0
		for _, path := range record.ArtifactPaths {
			if _, err := j.cleanupRootForPath(path); err != nil || !hasArtifactSHA256(record.Artifacts, path) {
				verified = false
				break
			}
		}
		if !verified || j.sharedArtifact(record) != "" || verifyArtifactFingerprints(record.Artifacts) != nil {
			continue
		}
		changed := false
		if _, err := j.ledger.Update(record.ID, func(current *Record) {
			if current.Status != StatusCleanupPending || !strings.HasPrefix(current.Error, unsafeRootErrorPrefix) {
				return
			}
			current.NextCleanupAt = now
			current.Error = "cleanup retry resumed after explicit cleanup-root configuration update"
			changed = true
		}); err != nil {
			return woken, err
		}
		if changed {
			woken++
		}
	}
	return woken, nil
}

func hasArtifactSHA256(artifacts []ArtifactRef, path string) bool {
	path = filepath.Clean(strings.TrimSpace(path))
	for _, artifact := range artifacts {
		if filepath.Clean(strings.TrimSpace(artifact.Path)) == path && strings.TrimSpace(artifact.SHA256) != "" {
			return true
		}
	}
	return false
}

func (j *Janitor) quarantineOnFingerprintMismatch(record Record, attempt int, now time.Time, fpErr error) {
	_, updateErr := j.ledger.finishCleanupRecord(record, func(current *Record) {
		current.Status = StatusCleanupPending
		current.Error = "cleanup blocked: " + fpErr.Error()
		current.CleanupAttempts = attempt
		current.NextCleanupAt = now.Add(cleanupRetryDelay(attempt))
		current.TransitionArtifacts(record.ArtifactPaths, ArtifactQuarantined, "cleanup_blocked", "fingerprint_changed", now)
		for index := range current.Artifacts {
			if current.Artifacts[index].State == ArtifactQuarantined {
				current.Artifacts[index].LastError = "fingerprint_changed"
			}
		}
	})
	if updateErr != nil {
		log.Printf("quarantine update failed for %s: %v", record.ID, updateErr)
	}
}

func verifyArtifactFingerprints(artifacts []ArtifactRef) error {
	for _, artifact := range artifacts {
		path := strings.TrimSpace(artifact.Path)
		if path == "" || (artifact.SizeBytes <= 0 && strings.TrimSpace(artifact.SHA256) == "") {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("stat artifact %q before deletion: %w", filepath.Base(path), err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("artifact %q replaced by symlink", filepath.Base(path))
		}
		if info.IsDir() {
			return fmt.Errorf("artifact %q replaced by directory", filepath.Base(path))
		}
		if artifact.SizeBytes > 0 && info.Size() != artifact.SizeBytes {
			return fmt.Errorf("artifact %q size changed (%d != %d)", filepath.Base(path), info.Size(), artifact.SizeBytes)
		}
		if expected := strings.ToLower(strings.TrimSpace(artifact.SHA256)); expected != "" {
			actual, err := fileSHA256(path)
			if err != nil {
				return fmt.Errorf("hash artifact %q before deletion: %w", filepath.Base(path), err)
			}
			if actual != expected {
				return fmt.Errorf("artifact %q sha256 changed", filepath.Base(path))
			}
		}
	}
	return nil
}

func verifyRootArtifactFingerprint(root *os.Root, rel string, info os.FileInfo, expected ArtifactRef) error {
	if expected.SizeBytes <= 0 && strings.TrimSpace(expected.SHA256) == "" {
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("artifact %q replaced by symlink", filepath.Base(rel))
	}
	if info.IsDir() {
		return fmt.Errorf("artifact %q replaced by directory", filepath.Base(rel))
	}
	if expected.SizeBytes > 0 && info.Size() != expected.SizeBytes {
		return fmt.Errorf("artifact %q size changed (%d != %d)", filepath.Base(rel), info.Size(), expected.SizeBytes)
	}
	if wantHash := strings.ToLower(strings.TrimSpace(expected.SHA256)); wantHash != "" {
		f, err := root.Open(rel)
		if err != nil {
			return fmt.Errorf("open artifact %q for fingerprint check: %w", filepath.Base(rel), err)
		}
		defer f.Close()
		openedInfo, err := f.Stat()
		if err != nil {
			return fmt.Errorf("stat opened artifact %q: %w", filepath.Base(rel), err)
		}
		if !os.SameFile(info, openedInfo) {
			return fmt.Errorf("artifact %q identity changed before deletion", filepath.Base(rel))
		}
		if expected.SizeBytes > 0 && openedInfo.Size() != expected.SizeBytes {
			return fmt.Errorf("artifact %q size changed (%d != %d)", filepath.Base(rel), openedInfo.Size(), expected.SizeBytes)
		}
		h := sha256.New()
		if _, err := media.CopyStream(context.Background(), h, f); err != nil {
			return fmt.Errorf("hash artifact %q before deletion: %w", filepath.Base(rel), err)
		}
		if hex.EncodeToString(h.Sum(nil)) != wantHash {
			return fmt.Errorf("artifact %q sha256 changed", filepath.Base(rel))
		}
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := media.CopyStream(context.Background(), h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// protectedArtifactPaths collects every artifact path that any other live
// record still refers to. It is the deletion-time ownership boundary: the
// janitor must not remove any of these paths even when they sit inside a
// directory this record owns.
func (j *Janitor) protectedArtifactPaths(selfID string) []string {
	if j == nil || j.ledger == nil {
		return nil
	}
	return j.ledger.protectedArtifactPaths(selfID)
}

// sharedArtifact returns a path of this record that another live record also
// refers to, or "" when every artifact is exclusively owned by this record.
//
// Two records share bytes when they name the same file (same spelling, hard
// link or another identity match), but also when one record's artifact
// directory contains the other record's file: removing the directory would
// destroy media the ledger still owes to that other record. Both directions
// of that containment are checked.
func (j *Janitor) sharedArtifact(record Record) string {
	if j == nil || j.ledger == nil || len(record.ArtifactPaths) == 0 {
		return ""
	}
	// Identity covers hard links and second spellings of the same file;
	// lexical containment covers a directory that owns another record's
	// files, which identity alone misses.
	shared, referenced := j.ledger.ArtifactSharedWithLiveRecord(record.ID, record.ArtifactPaths)
	if !referenced {
		return ""
	}
	return shared
}

// pathContains reports whether dir is candidate itself or one of its
// ancestors, after lexical cleaning.
func pathContains(dir, candidate string) bool {
	if dir == "" || candidate == "" {
		return false
	}
	rel, err := filepath.Rel(dir, candidate)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// eligibleForCleanup covers every outcome of a bot-owned download: a delivered
// task past its short retention, a failed one past the longer retry window, and
// a cleanup that previously failed and is now due for another attempt.
//
// A failed cleanup must never become a permanent terminal state. Keeping
// cleanup_pending eligible (once its backoff window elapses) is what makes the
// retry possible; it does not weaken path safety, because every attempt
// revalidates each path against the configured cleanup root before deleting.
func eligibleForCleanup(record Record, now time.Time) bool {
	if !record.ManagedByTGBot || record.CleanupAfter.IsZero() || record.CleanupAfter.After(now) {
		return false
	}
	// A worker that still holds an execution lease may be reading the media
	// right now; the queue gate re-checked here is the last line of defense
	// between a release decision and the filesystem.
	if record.queueExecutionActive(now) {
		return false
	}
	// An unknown delivery outcome may already have been published, and it may
	// still need these exact bytes for a retry. Deleting them destroys the only
	// evidence that lets an operator decide, so uncertainty beats disk space.
	if record.UncertainDeliveryCount() > 0 {
		return false
	}
	// A quarantined artifact is preserved media, not garbage.
	if record.hasQuarantinedArtifact() {
		return false
	}
	for _, artifact := range normalizeArtifacts(record) {
		if artifact.State == ArtifactDeleted {
			continue
		}
		if artifact.Owner != SourceOwnedByTGBot || artifact.DeletePolicy != DeleteAfterRetention || artifact.RetainUntil.After(now) {
			return false
		}
	}
	// A failed or unfinished delivery means this artifact is the only copy of
	// something an operator may still retry. A retention deadline must not
	// overrule that: a download can be gone from its source, so "just fetch it
	// again" is not a recovery plan. Reclaiming this class needs an explicit
	// human decision, not a timer.
	if record.FailedDeliveryCount() > 0 || !record.RequiredDeliveriesSettled() {
		return false
	}
	// Optional targets count too. A Bilibili upload that is still pending or
	// running is a live consumer of these bytes, even when every required
	// target already succeeded; deleting now breaks that upload.
	if record.PendingDeliveryCount() > 0 {
		return false
	}
	// No success receipt anywhere means nothing proves the content was ever
	// published. All-failed, all-skipped and zero-target artifacts are kept by
	// default; only an operator release with a real receipt may lift this.
	if record.SuccessfulDeliveryCount() == 0 {
		return false
	}
	// A bare "skipped" (cancellation, retention expiry) is not an operator
	// release. Only a persisted abandon may lift a skipped dependency.
	if !record.AllDeliveriesSettledForCleanup() {
		return false
	}
	switch record.Status {
	case StatusDone, StatusFailed, StatusCleanupPending:
	default:
		return false
	}
	if !record.NextCleanupAt.IsZero() && record.NextCleanupAt.After(now) {
		return false
	}
	return true
}

// artifactRelPath returns path relative to cleanupRoot after lexical validation.
func artifactRelPath(cleanupRoot, path string) (string, error) {
	root, err := filepath.Abs(cleanupRoot)
	if err != nil {
		return "", err
	}
	clean, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Rel(root, clean)
}

type fingerprintMismatchError struct{ err error }

func (e fingerprintMismatchError) Error() string { return e.err.Error() }
func (e fingerprintMismatchError) Unwrap() error { return e.err }

func removeArtifacts(cleanupRoot string, paths []string, protected []string) error {
	removeErr, _ := removeArtifactsWithFingerprints(cleanupRoot, paths, protected, nil)
	return removeErr
}

func removeArtifactsWithFingerprints(cleanupRoot string, paths []string, protected []string, artifacts []ArtifactRef) (removeErr error, fpErr error) {
	// os.Root confines every operation to the opened directory: it follows
	// symlinks only while they stay inside the root and refuses any name that
	// resolves outside. That closes the window where a parent directory inside
	// the root is replaced by a symlink between validation and removal.
	root, err := os.OpenRoot(cleanupRoot)
	if err != nil {
		return fmt.Errorf("open cleanup root: %w", err), nil
	}
	defer root.Close()

	guard, err := newCleanupGuard(cleanupRoot, protected)
	if err != nil {
		return err, nil
	}

	fpByRel := make(map[string]ArtifactRef, len(artifacts))
	for _, a := range artifacts {
		p := strings.TrimSpace(a.Path)
		if p == "" || (a.SizeBytes <= 0 && strings.TrimSpace(a.SHA256) == "") {
			continue
		}
		if rel, relErr := artifactRelPath(cleanupRoot, p); relErr == nil {
			fpByRel[filepath.ToSlash(filepath.Clean(rel))] = a
		}
	}

	for _, path := range paths {
		if err := validateArtifactPath(cleanupRoot, path); err != nil {
			return err, nil
		}
		rel, err := artifactRelPath(cleanupRoot, path)
		if err != nil {
			return err, nil
		}
		if err := removeArtifactEntry(root, rel, path, guard, fpByRel); err != nil {
			var fpMismatch fingerprintMismatchError
			if errors.As(err, &fpMismatch) {
				return nil, fpMismatch.err
			}
			return err, nil
		}
	}
	return nil, nil
}

// cleanupGuard is the deletion-time ownership boundary. It refuses to remove
// anything another live ledger record still refers to, whether the match is
// by path (the entry is the protected path itself, or a directory containing
// it) or by identity (a hard link to a protected path elsewhere).
type cleanupGuard struct {
	// protectedRel holds each protected path relative to the cleanup root.
	// An empty string means the path lives outside this root, so only an
	// identity match can apply.
	protectedRel []string
	protectedAbs []string
}

func newCleanupGuard(cleanupRoot string, protected []string) (*cleanupGuard, error) {
	rootAbs, err := filepath.Abs(cleanupRoot)
	if err != nil {
		return nil, err
	}
	guard := &cleanupGuard{}
	for _, path := range protected {
		clean := filepath.Clean(strings.TrimSpace(path))
		if clean == "." || clean == "" {
			continue
		}
		guard.protectedAbs = append(guard.protectedAbs, clean)
		rel := ""
		if abs, err := filepath.Abs(clean); err == nil {
			if candidate, relErr := filepath.Rel(rootAbs, abs); relErr == nil &&
				candidate != ".." && !strings.HasPrefix(candidate, ".."+string(filepath.Separator)) && !filepath.IsAbs(candidate) {
				rel = candidate
			}
		}
		guard.protectedRel = append(guard.protectedRel, rel)
	}
	return guard, nil
}

// blocked reports why the given entry must not be removed, or "" when it is
// safe. rel is the entry's path relative to the cleanup root and info comes
// from the root handle, so the identity comparison is made against the file
// that is actually about to be removed, not against a stale lookup.
func (g *cleanupGuard) blocked(rel string, info os.FileInfo) string {
	if g == nil {
		return ""
	}
	normalized := filepath.ToSlash(filepath.Clean(rel))
	for index, protectedRel := range g.protectedRel {
		if protectedRel != "" {
			protected := filepath.ToSlash(filepath.Clean(protectedRel))
			if normalized == protected {
				return "path belongs to another ledger record: " + g.protectedAbs[index]
			}
			if strings.HasPrefix(protected, normalized+"/") {
				return "directory contains a path owned by another ledger record: " + g.protectedAbs[index]
			}
		}
		if protectedInfo, err := os.Lstat(g.protectedAbs[index]); err == nil && os.SameFile(info, protectedInfo) {
			return "hard link to a path owned by another ledger record: " + g.protectedAbs[index]
		}
	}
	return ""
}

// removeArtifactEntry removes one artifact through the root handle.
//
// A directory is never removed with RemoveAll: its children are removed one
// by one, each re-checked against the ownership guard, and the directory
// itself is only removed after that. A file that appears between the listing
// and the final removal therefore makes the directory removal fail (cleanup
// is retried later) instead of being silently destroyed with the tree.
func removeArtifactEntry(root *os.Root, rel, originalPath string, guard *cleanupGuard, fpByRel map[string]ArtifactRef) error {
	info, err := root.Lstat(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// A symlink is never an artifact we produced. Removing it would leave
	// the real target in place while the ledger records "deleted".
	if info.Mode()&os.ModeSymlink != 0 {
		if _, hasFP := fpByRel[filepath.ToSlash(filepath.Clean(rel))]; hasFP {
			return fingerprintMismatchError{err: fmt.Errorf("artifact %q replaced by symlink", filepath.Base(originalPath))}
		}
		return fmt.Errorf("refusing to remove symlink artifact %q", originalPath)
	}
	if reason := guard.blocked(rel, info); reason != "" {
		return errors.New(reason)
	}
	if !info.IsDir() {
		if expected, hasFP := fpByRel[filepath.ToSlash(filepath.Clean(rel))]; hasFP {
			if fpErr := verifyRootArtifactFingerprint(root, rel, info, expected); fpErr != nil {
				return fingerprintMismatchError{err: fpErr}
			}
		}
		if err := root.Remove(rel); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if _, hasFP := fpByRel[filepath.ToSlash(filepath.Clean(rel))]; hasFP {
		return fingerprintMismatchError{err: fmt.Errorf("artifact %q replaced by directory", filepath.Base(originalPath))}
	}
	dirFile, err := root.Open(rel)
	if err != nil {
		return err
	}
	entries, err := dirFile.ReadDir(-1)
	closeErr := dirFile.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	for _, entry := range entries {
		childRel := filepath.Join(rel, entry.Name())
		// A symlink inside the tree is not owned content either; refuse the
		// whole removal rather than unlinking a name we cannot vouch for.
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to traverse symlink %q during cleanup of %q", childRel, originalPath)
		}
		childInfo, err := root.Lstat(childRel)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if reason := guard.blocked(childRel, childInfo); reason != "" {
			return errors.New(reason)
		}
		if childInfo.IsDir() {
			if err := removeArtifactEntry(root, childRel, filepath.Join(originalPath, entry.Name()), guard, fpByRel); err != nil {
				return err
			}
			continue
		}
		if err := root.Remove(childRel); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	// Fails while a racing writer recreated an entry: cleanup is retried
	// later instead of deleting whatever appeared underneath us.
	return root.Remove(rel)
}

// sameFileIdentity reports whether two paths name the same file, including
// through hard links or a different spelling of the same location.
func sameFileIdentity(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
}

// resolveExistingPrefix resolves symlinks on the deepest existing ancestor of
// target and re-appends the missing tail. EvalSymlinks alone fails for a path
// that does not exist yet, and filepath.Abs alone never resolves a symlinked
// parent — which is exactly how a cleanup could escape its root.
func resolveExistingPrefix(target string) (string, error) {
	remaining := make([]string, 0, 4)
	current := target
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for index := len(remaining) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, remaining[index])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		remaining = append(remaining, filepath.Base(current))
		current = parent
	}
}

func validateArtifactPath(cleanupRoot, path string) error {
	cleanupRoot = strings.TrimSpace(cleanupRoot)
	path = strings.TrimSpace(path)
	if cleanupRoot == "" || path == "" {
		return errors.New("empty artifact path")
	}
	root, err := filepath.Abs(cleanupRoot)
	if err != nil {
		return err
	}
	clean, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if clean == root || clean == filepath.VolumeName(clean)+string(filepath.Separator) {
		return fmt.Errorf("unsafe artifact path: %q", path)
	}
	rel, err := filepath.Rel(root, clean)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("unsafe artifact path: %q", path)
	}

	// Lexical containment is not enough: a directory inside the root can be a
	// symlink to somewhere else, and RemoveAll would then delete real files
	// outside the root. Re-check after resolving every symlink.
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("cleanup root unavailable: %w", err)
	}
	resolvedPath, err := resolveExistingPrefix(clean)
	if err != nil {
		return fmt.Errorf("cannot resolve artifact path %q: %w", path, err)
	}
	resolvedRel, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) || filepath.IsAbs(resolvedRel) {
		return fmt.Errorf("unsafe artifact path (symlink escape): %q", path)
	}
	return nil
}

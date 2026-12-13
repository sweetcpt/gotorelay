package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gotobot/internal/media"
)

// BatchSnapshot is a normalized, offline snapshot of the current owners,
// source bindings, histories and durable task state. It contains no secrets,
// but account identifiers and content IDs are still private operational data.
// The CLI reports only aggregate results and never writes this input.
type BatchSnapshot struct {
	FormatVersion     int                    `json:"format_version"`
	InventoryComplete bool                   `json:"inventory_complete"`
	ProducersPaused   bool                   `json:"producers_paused"`
	DrainSamples      []DrainSample          `json:"drain_samples"`
	Sources           []SourceSnapshot       `json:"sources"`
	UnscopedTasks     []UnscopedTaskSnapshot `json:"unscoped_tasks,omitempty"`
	ExternalBlockers  []string               `json:"external_blockers,omitempty"`
	Evidence          []EvidenceFile         `json:"evidence"`
	RollbackBackups   []EvidenceFile         `json:"rollback_backups"`
}

type DrainSample struct {
	CapturedAt       time.Time `json:"captured_at"`
	LegacyInFlight   int       `json:"legacy_in_flight"`
	GoInFlight       int       `json:"go_in_flight"`
	ActiveRecordings int       `json:"active_recordings"`
}

type SourceSnapshot struct {
	Platform              string            `json:"platform"`
	AccountID             string            `json:"account_id"`
	Stream                string            `json:"stream"`
	LegacyOwnerEnabled    bool              `json:"legacy_owner_enabled"`
	GoOwnerEnabled        bool              `json:"go_owner_enabled"`
	GoConfigured          bool              `json:"go_configured"`
	LegacyIdentity        IdentitySnapshot  `json:"legacy_identity"`
	GoIdentity            IdentitySnapshot  `json:"go_identity"`
	AuditBlockers         []string          `json:"audit_blockers,omitempty"`
	LegacyPoolFingerprint string            `json:"legacy_pool_fingerprint,omitempty"`
	GoPoolFingerprint     string            `json:"go_pool_fingerprint,omitempty"`
	LegacySeen            []HistorySnapshot `json:"legacy_seen"`
	GoObserved            []HistorySnapshot `json:"go_observed"`
	GoArchive             []HistorySnapshot `json:"go_archive"`
	PreparedSeeds         []HistorySnapshot `json:"prepared_seeds,omitempty"`
	Tasks                 []TaskSnapshot    `json:"tasks,omitempty"`
}

type IdentitySnapshot struct {
	AccountID  string   `json:"account_id"`
	PersonID   string   `json:"person_id"`
	BindingID  string   `json:"binding_id"`
	SourceID   string   `json:"source_id"`
	ProfileURL string   `json:"profile_url,omitempty"`
	TargetIDs  []string `json:"target_ids"`
}

type HistorySnapshot struct {
	ContentID string `json:"content_id"`
	Status    string `json:"status"`
}

type TaskSnapshot struct {
	ContentID         string             `json:"content_id"`
	Status            string             `json:"status"`
	CleanupAuthorized bool               `json:"cleanup_authorized"`
	Deliveries        []DeliverySnapshot `json:"deliveries"`
}

type UnscopedTaskSnapshot struct {
	Platform  string       `json:"platform,omitempty"`
	AccountID string       `json:"account_id,omitempty"`
	Reason    string       `json:"reason,omitempty"`
	Task      TaskSnapshot `json:"task"`
}

type DeliverySnapshot struct {
	TargetID        string `json:"target_id"`
	Required        bool   `json:"required"`
	Status          string `json:"status"`
	ReceiptVerified bool   `json:"receipt_verified"`
}

type EvidenceFile struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type PlatformSummary struct {
	Platform              string `json:"platform"`
	Sources               int    `json:"sources"`
	LegacyHistory         int    `json:"legacy_history"`
	GoArchive             int    `json:"go_archive"`
	HistoryGaps           int    `json:"history_gaps"`
	NewContentGaps        int    `json:"new_content_gaps"`
	PreparedSeeds         int    `json:"prepared_seeds"`
	InFlightTasks         int    `json:"in_flight_tasks"`
	UncertainReceipts     int    `json:"uncertain_receipts"`
	FailedFilesPreserved  int    `json:"failed_files_preserved"`
	CleanupGateViolations int    `json:"cleanup_gate_violations"`
	UnscopedTasks         int    `json:"unscoped_tasks"`
}

type BatchPreflightReport struct {
	FormatVersion             int               `json:"format_version"`
	DryRun                    bool              `json:"dry_run"`
	SnapshotSHA256            string            `json:"snapshot_sha256"`
	InventoryComplete         bool              `json:"inventory_complete"`
	UnscopedTasks             int               `json:"unscoped_tasks"`
	ReadyForCutover           bool              `json:"ready_for_cutover"`
	MonitorRetirementReady    bool              `json:"monitor_retirement_ready"`
	MonitorRetirementBlockers []string          `json:"monitor_retirement_blockers"`
	RollbackAssetsVerified    bool              `json:"rollback_assets_verified"`
	RollbackExecutable        bool              `json:"rollback_executable"`
	NeverReplayUncertain      bool              `json:"never_replay_uncertain"`
	InFlightTasks             int               `json:"in_flight_tasks"`
	UncertainReceipts         int               `json:"uncertain_receipts"`
	NewContentGaps            int               `json:"new_content_gaps"`
	FailedFilesPreserved      int               `json:"failed_files_preserved"`
	CleanupGateViolations     int               `json:"cleanup_gate_violations"`
	Platforms                 []PlatformSummary `json:"platforms"`
	Accounts                  []AccountCoverage `json:"accounts"`
	GlobalBlockers            []string          `json:"global_blockers"`
	Blockers                  []string          `json:"blockers"`
	RollbackPlan              []string          `json:"rollback_plan"`
}

type AccountCoverage struct {
	Platform                  string   `json:"platform"`
	Stream                    string   `json:"stream"`
	AccountRef                string   `json:"account_ref"`
	ReadyForCutover           bool     `json:"ready_for_cutover"`
	Blockers                  []string `json:"blockers"`
	MonitorScope              bool     `json:"monitor_scope,omitempty"`
	MonitorRetirementReady    bool     `json:"monitor_retirement_ready,omitempty"`
	MonitorRetirementBlockers []string `json:"monitor_retirement_blockers,omitempty"`
}

var requiredScopes = map[string][]string{
	"x":          {"timeline"},
	"instagram":  {"stories", "feed_reels"},
	"youtube":    {"videos"},
	"tiktok":     {"videos"},
	"melink":     {"chat"},
	"joylink":    {"chat"},
	"showroom":   {"live"},
	"streamlink": {"live"},
}

var commonEvidenceKinds = []string{
	"go_config", "source_registry", "delivery_rules", "collector_state", "archive", "task_ledger", "drain_snapshot",
}

var commonRollbackKinds = []string{
	"previous_code", "go_config", "source_registry", "delivery_rules", "collector_state", "archive", "task_ledger",
}

// BuildBatchPreflight validates an offline operator snapshot without changing
// it or any referenced file. The same snapshot bytes always produce the same
// report. It never claims real platform delivery or makes a production switch.
func BuildBatchPreflight(snapshot BatchSnapshot) (BatchPreflightReport, error) {
	if snapshot.FormatVersion != 1 {
		return BatchPreflightReport{}, errors.New("unsupported migration preflight snapshot version")
	}
	canonical, err := json.Marshal(snapshot)
	if err != nil {
		return BatchPreflightReport{}, errors.New("migration preflight snapshot cannot be encoded")
	}
	sum := sha256.Sum256(canonical)
	report := BatchPreflightReport{
		FormatVersion:             1,
		DryRun:                    true,
		SnapshotSHA256:            hex.EncodeToString(sum[:]),
		InventoryComplete:         snapshot.InventoryComplete,
		NeverReplayUncertain:      true,
		Platforms:                 []PlatformSummary{},
		Accounts:                  []AccountCoverage{},
		GlobalBlockers:            []string{},
		MonitorRetirementBlockers: []string{},
		Blockers:                  []string{},
		RollbackPlan: []string{
			"stop the currently owned collector and recorder services, then verify their processes have exited",
			"reconcile every post-cutover source item and destination receipt into the version being restored",
			"freeze uncertain submissions for manual readback; never replay them during rollback",
			"keep the newest collector state, archive, task ledger, receipts, Instagram pool state and rotated credentials",
			"restore only code and compatible configuration; never overwrite current business state with an older snapshot",
		},
	}
	blockers := map[string]struct{}{}
	globalBlockers := map[string]struct{}{}
	addGlobalBlocker := func(code string) {
		blockers[code] = struct{}{}
		globalBlockers[code] = struct{}{}
	}
	if !snapshot.InventoryComplete {
		addGlobalBlocker("inventory_incomplete")
	}
	if len(snapshot.Sources) == 0 {
		addGlobalBlocker("inventory_empty")
	}
	for _, code := range snapshot.ExternalBlockers {
		code = strings.TrimSpace(code)
		if code == "" || strings.ContainsAny(code, " \t\r\n\x00") {
			return BatchPreflightReport{}, errors.New("migration preflight contains an invalid external blocker code")
		}
		addGlobalBlocker(code)
	}
	if !snapshot.ProducersPaused {
		addGlobalBlocker("producers_not_paused")
	}
	if !drainComplete(snapshot.DrainSamples) {
		addGlobalBlocker("drain_incomplete")
	}

	platforms := map[string]*PlatformSummary{}
	seenSources := map[string]struct{}{}
	identityOwners := map[string]string{}
	monitorRetirementBlockers := map[string]struct{}{}
	needsMonitor := false
	needsInstagramPool := false
	needsTikTokState := false
	for _, raw := range snapshot.Sources {
		source := raw
		source.Platform = strings.ToLower(strings.TrimSpace(source.Platform))
		source.AccountID = strings.TrimSpace(source.AccountID)
		source.Stream = strings.ToLower(strings.TrimSpace(source.Stream))
		if !validScope(source.Platform, source.Stream) || source.AccountID == "" {
			return BatchPreflightReport{}, errors.New("migration preflight contains an invalid platform, account or stream")
		}
		sourceKey := source.Platform + "\x00" + strings.ToLower(source.AccountID) + "\x00" + source.Stream
		if _, exists := seenSources[sourceKey]; exists {
			return BatchPreflightReport{}, errors.New("migration preflight contains a duplicate source stream")
		}
		seenSources[sourceKey] = struct{}{}
		if platforms[source.Platform] == nil {
			platforms[source.Platform] = &PlatformSummary{Platform: source.Platform}
		}
		summary := platforms[source.Platform]
		summary.Sources++
		sourceBlockers := map[string]struct{}{}
		addSourceBlocker := func(code string) {
			blockers[code] = struct{}{}
			sourceBlockers[code] = struct{}{}
		}
		for _, code := range source.AuditBlockers {
			code = strings.TrimSpace(code)
			if code == "" || strings.ContainsAny(code, " \t\r\n\x00") {
				return BatchPreflightReport{}, errors.New("migration preflight contains an invalid account blocker code")
			}
			addSourceBlocker(code)
		}
		monitorScope := source.Platform == "x" || source.Platform == "instagram" || source.Platform == "youtube"
		accountMonitorBlockers := map[string]struct{}{}
		if source.Platform == "x" || source.Platform == "instagram" || source.Platform == "youtube" {
			needsMonitor = true
			if source.LegacyOwnerEnabled {
				monitorRetirementBlockers["monitor_scheduler_still_owns_sources"] = struct{}{}
				accountMonitorBlockers["monitor_scheduler_still_owns_sources"] = struct{}{}
			}
			if !source.GoOwnerEnabled {
				monitorRetirementBlockers["go_owner_not_active"] = struct{}{}
				accountMonitorBlockers["go_owner_not_active"] = struct{}{}
			}
			if !source.GoConfigured {
				monitorRetirementBlockers["go_source_not_configured"] = struct{}{}
				accountMonitorBlockers["go_source_not_configured"] = struct{}{}
			}
		}
		if source.Platform == "instagram" {
			needsInstagramPool = true
		}
		if source.Platform == "tiktok" {
			needsTikTokState = true
		}
		if source.LegacyOwnerEnabled == source.GoOwnerEnabled {
			if source.LegacyOwnerEnabled {
				addSourceBlocker("owner_conflict")
			} else {
				addSourceBlocker("owner_missing")
			}
		}
		if (source.Platform == "melink" || source.Platform == "joylink") && (!source.GoOwnerEnabled || source.LegacyOwnerEnabled) {
			addSourceBlocker("owner_conflict")
		}
		if !source.GoConfigured {
			addSourceBlocker("go_config_missing")
		}
		if !compatibleIdentity(source) {
			addSourceBlocker("config_mismatch")
		}
		if source.Platform == "instagram" && (strings.TrimSpace(source.LegacyPoolFingerprint) == "" || source.LegacyPoolFingerprint != source.GoPoolFingerprint) {
			addSourceBlocker("instagram_pool_mismatch")
		}
		registryKey := strings.ToLower(source.GoIdentity.SourceID)
		if previous, exists := identityOwners[registryKey]; registryKey != "" && exists && previous != strings.ToLower(source.AccountID) {
			addSourceBlocker("source_identity_collision")
		} else if registryKey != "" {
			identityOwners[registryKey] = strings.ToLower(source.AccountID)
		}

		legacyIDs := historyIndex(source.LegacySeen)
		observedIDs := historyIndex(source.GoObserved)
		archiveIDs := historyIndex(source.GoArchive)
		seedIDs := historyIndex(source.PreparedSeeds)
		if legacyIDs == nil || observedIDs == nil || archiveIDs == nil || seedIDs == nil {
			return BatchPreflightReport{}, errors.New("migration preflight contains invalid or duplicate history identifiers")
		}
		for id, archive := range archiveIDs {
			if !knownArchiveState(archive.Status) {
				addSourceBlocker("unknown_archive_state")
			}
			if archive.Status == "legacy_completed" && !hasVerifiedTask(source.Tasks, id) {
				addSourceBlocker("legacy_success_unverified")
			}
		}
		summary.LegacyHistory += len(legacyIDs)
		summary.GoArchive += len(archiveIDs)
		newContentGapIDs := map[string]struct{}{}
		for id := range legacyIDs {
			_, archived := archiveIDs[id]
			if archived {
				continue
			}
			if seed, prepared := seedIDs[id]; prepared {
				summary.PreparedSeeds++
				if seed.Status != "legacy_seen" {
					addSourceBlocker("seed_status_invalid")
				}
				addSourceBlocker("seed_not_applied")
			} else {
				summary.HistoryGaps++
				addSourceBlocker("history_gap")
			}
		}
		for id := range seedIDs {
			if _, exists := legacyIDs[id]; !exists {
				addSourceBlocker("seed_not_in_legacy_history")
			}
		}
		for id := range observedIDs {
			if _, archived := archiveIDs[id]; !archived {
				newContentGapIDs[id] = struct{}{}
				addSourceBlocker("new_content_gap")
			}
		}

		taskContentIDs := map[string]struct{}{}
		for _, task := range source.Tasks {
			contentID := strings.TrimSpace(task.ContentID)
			if contentID == "" {
				return BatchPreflightReport{}, errors.New("migration preflight contains a task without a source content identity")
			}
			if _, duplicate := taskContentIDs[contentID]; duplicate {
				addSourceBlocker("duplicate_task_identity")
			}
			taskContentIDs[contentID] = struct{}{}
			if _, archived := archiveIDs[contentID]; !archived {
				newContentGapIDs[contentID] = struct{}{}
				addSourceBlocker("task_archive_gap")
			}
			state := strings.ToLower(strings.TrimSpace(task.Status))
			inFlight := isInFlightState(state)
			uncertain := state == "uncertain" || state == "unknown"
			failed := state == "failed"
			if !knownTaskState(state) {
				addSourceBlocker("unknown_task_state")
				uncertain = true
			}
			required := 0
			receiptsOK := true
			seenTargets := map[string]struct{}{}
			for _, delivery := range task.Deliveries {
				targetID := strings.TrimSpace(delivery.TargetID)
				if targetID == "" {
					return BatchPreflightReport{}, errors.New("migration preflight contains a delivery without a target identity")
				}
				if _, duplicate := seenTargets[targetID]; duplicate {
					return BatchPreflightReport{}, errors.New("migration preflight contains duplicate task targets")
				}
				seenTargets[targetID] = struct{}{}
				deliveryState := strings.ToLower(strings.TrimSpace(delivery.Status))
				if !knownDeliveryState(deliveryState) {
					addSourceBlocker("unknown_delivery_state")
					uncertain = true
				}
				if delivery.Required {
					required++
					if !isVerifiedSuccess(deliveryState, delivery.ReceiptVerified) {
						receiptsOK = false
					}
				}
				if isInFlightState(deliveryState) {
					inFlight = true
				}
				if deliveryState == "uncertain" || deliveryState == "unknown" {
					uncertain = true
				}
				if deliveryState == "failed" {
					failed = true
				}
			}
			if inFlight {
				report.InFlightTasks++
				summary.InFlightTasks++
				addSourceBlocker("tasks_in_flight")
			}
			if uncertain {
				report.UncertainReceipts++
				summary.UncertainReceipts++
				addSourceBlocker("uncertain_receipt")
			}
			if failed {
				report.FailedFilesPreserved++
				summary.FailedFilesPreserved++
			}
			if task.CleanupAuthorized && (required == 0 || !receiptsOK || state != "done" && state != "success" && state != "cleaned") {
				report.CleanupGateViolations++
				summary.CleanupGateViolations++
				addSourceBlocker("cleanup_gate_violation")
			}
		}
		summary.NewContentGaps += len(newContentGapIDs)
		report.NewContentGaps += len(newContentGapIDs)
		accountBlockerList := sortedKeys(sourceBlockers)
		account := AccountCoverage{
			Platform: source.Platform, Stream: source.Stream,
			AccountRef:      accountReference(source.Platform, source.AccountID, source.Stream),
			ReadyForCutover: len(accountBlockerList) == 0, Blockers: accountBlockerList,
			MonitorScope:              monitorScope,
			MonitorRetirementReady:    monitorScope && len(accountMonitorBlockers) == 0,
			MonitorRetirementBlockers: sortedKeys(accountMonitorBlockers),
		}
		report.Accounts = append(report.Accounts, account)
	}
	for _, unscoped := range snapshot.UnscopedTasks {
		platform := strings.ToLower(strings.TrimSpace(unscoped.Platform))
		if platform == "" {
			platform = "unknown"
		}
		if platforms[platform] == nil {
			platforms[platform] = &PlatformSummary{Platform: platform}
		}
		summary := platforms[platform]
		report.UnscopedTasks++
		summary.UnscopedTasks++
		addGlobalBlocker("task_source_identity_missing")
		if strings.TrimSpace(unscoped.Reason) == "source_unmapped" {
			addGlobalBlocker("task_source_unmapped")
		}
		state := strings.ToLower(strings.TrimSpace(unscoped.Task.Status))
		inFlight := isInFlightState(state)
		uncertain := state == "uncertain" || state == "unknown"
		failed := state == "failed"
		if !knownTaskState(state) {
			addGlobalBlocker("unknown_task_state")
			uncertain = true
		}
		required := 0
		receiptsOK := true
		seenTargets := map[string]struct{}{}
		for _, delivery := range unscoped.Task.Deliveries {
			targetID := strings.TrimSpace(delivery.TargetID)
			if targetID == "" {
				return BatchPreflightReport{}, errors.New("migration preflight contains a delivery without a target identity")
			}
			if _, duplicate := seenTargets[targetID]; duplicate {
				return BatchPreflightReport{}, errors.New("migration preflight contains duplicate task targets")
			}
			seenTargets[targetID] = struct{}{}
			deliveryState := strings.ToLower(strings.TrimSpace(delivery.Status))
			if !knownDeliveryState(deliveryState) {
				addGlobalBlocker("unknown_delivery_state")
				uncertain = true
			}
			if delivery.Required {
				required++
				if !isVerifiedSuccess(deliveryState, delivery.ReceiptVerified) {
					receiptsOK = false
				}
			}
			if isInFlightState(deliveryState) {
				inFlight = true
			}
			if deliveryState == "uncertain" || deliveryState == "unknown" {
				uncertain = true
			}
			if deliveryState == "failed" {
				failed = true
			}
		}
		if inFlight {
			report.InFlightTasks++
			summary.InFlightTasks++
			addGlobalBlocker("tasks_in_flight")
		}
		if uncertain {
			report.UncertainReceipts++
			summary.UncertainReceipts++
			addGlobalBlocker("uncertain_receipt")
		}
		if failed {
			report.FailedFilesPreserved++
			summary.FailedFilesPreserved++
		}
		if unscoped.Task.CleanupAuthorized && (required == 0 || !receiptsOK || state != "done" && state != "success" && state != "cleaned") {
			report.CleanupGateViolations++
			summary.CleanupGateViolations++
			addGlobalBlocker("cleanup_gate_violation")
		}
	}
	if !requiredEvidencePresent(snapshot.Evidence, evidenceRequirements(needsMonitor, needsInstagramPool, needsTikTokState)) {
		addGlobalBlocker("evidence_incomplete")
	}
	if !evidenceFilesMatch(snapshot.Evidence) {
		addGlobalBlocker("evidence_mismatch")
	}
	requiredBackups := rollbackRequirements(needsMonitor, needsInstagramPool, needsTikTokState)
	report.RollbackAssetsVerified = requiredEvidencePresent(snapshot.RollbackBackups, requiredBackups) && evidenceFilesMatch(snapshot.RollbackBackups)
	if !report.RollbackAssetsVerified {
		addGlobalBlocker("rollback_asset_mismatch")
	}
	// The local planner intentionally cannot execute a rollback: after a real
	// cutover the old state needs an evidence-backed delta reconciliation.
	report.RollbackExecutable = false

	platformNames := make([]string, 0, len(platforms))
	for platform := range platforms {
		platformNames = append(platformNames, platform)
	}
	sort.Strings(platformNames)
	for _, platform := range platformNames {
		report.Platforms = append(report.Platforms, *platforms[platform])
	}
	for code := range blockers {
		report.Blockers = append(report.Blockers, code)
	}
	for code := range globalBlockers {
		report.GlobalBlockers = append(report.GlobalBlockers, code)
	}
	sort.Strings(report.GlobalBlockers)
	for code := range monitorRetirementBlockers {
		report.MonitorRetirementBlockers = append(report.MonitorRetirementBlockers, code)
	}
	if len(snapshot.Sources) == 0 {
		report.MonitorRetirementBlockers = append(report.MonitorRetirementBlockers, "source_inventory_empty")
	}
	sort.Strings(report.MonitorRetirementBlockers)
	sort.Slice(report.Accounts, func(i, j int) bool {
		if report.Accounts[i].Platform != report.Accounts[j].Platform {
			return report.Accounts[i].Platform < report.Accounts[j].Platform
		}
		if report.Accounts[i].Stream != report.Accounts[j].Stream {
			return report.Accounts[i].Stream < report.Accounts[j].Stream
		}
		return report.Accounts[i].AccountRef < report.Accounts[j].AccountRef
	})
	if len(globalBlockers) > 0 {
		globalCodes := sortedKeys(globalBlockers)
		for index := range report.Accounts {
			account := &report.Accounts[index]
			account.Blockers = mergeBlockers(account.Blockers, globalCodes)
			account.ReadyForCutover = false
			if account.MonitorScope {
				account.MonitorRetirementBlockers = mergeBlockers(account.MonitorRetirementBlockers, globalCodes)
				account.MonitorRetirementReady = false
			}
		}
	}
	report.MonitorRetirementReady = len(snapshot.Sources) > 0 && len(report.MonitorRetirementBlockers) == 0 && len(globalBlockers) == 0
	sort.Strings(report.Blockers)
	report.ReadyForCutover = len(report.Blockers) == 0
	return report, nil
}

func mergeBlockers(existing, additional []string) []string {
	values := make(map[string]struct{}, len(existing)+len(additional))
	for _, value := range existing {
		values[value] = struct{}{}
	}
	for _, value := range additional {
		values[value] = struct{}{}
	}
	return sortedKeys(values)
}

func validScope(platform, stream string) bool {
	if platform == "youtube" && stream == "live" {
		return true
	}
	for _, candidate := range requiredScopes[platform] {
		if candidate == stream {
			return true
		}
	}
	return false
}

func sortedKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func accountReference(platform, accountID, stream string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(platform) + "\x00" + strings.ToLower(accountID) + "\x00" + strings.ToLower(stream)))
	return hex.EncodeToString(sum[:8])
}

func compatibleIdentity(source SourceSnapshot) bool {
	legacy, current := source.LegacyIdentity, source.GoIdentity
	if !same(legacy.AccountID, current.AccountID) || !same(source.AccountID, current.AccountID) ||
		!same(legacy.SourceID, current.SourceID) {
		return false
	}
	switch source.Platform {
	case "x", "instagram", "youtube":
		if !same(legacy.PersonID, current.PersonID) || !same(legacy.BindingID, current.BindingID) || !sameProfile(legacy.ProfileURL, current.ProfileURL) {
			return false
		}
	case "tiktok":
		if legacy.PersonID != "" || current.PersonID != "" || legacy.BindingID != "" || current.BindingID != "" {
			if !same(legacy.PersonID, current.PersonID) || !same(legacy.BindingID, current.BindingID) {
				return false
			}
		}
		if !sameProfile(legacy.ProfileURL, current.ProfileURL) {
			return false
		}
	case "melink", "joylink", "showroom", "streamlink":
		if legacy.PersonID != "" || current.PersonID != "" || legacy.BindingID != "" || current.BindingID != "" {
			if !same(legacy.PersonID, current.PersonID) || !same(legacy.BindingID, current.BindingID) {
				return false
			}
		}
	default:
		return false
	}
	left := canonicalSet(legacy.TargetIDs)
	right := canonicalSet(current.TargetIDs)
	if right == nil || len(right) == 0 {
		return false
	}
	if len(left) == 0 {
		return source.Platform == "melink" || source.Platform == "joylink" || source.Platform == "showroom" || source.Platform == "streamlink"
	}
	for id := range left {
		if _, exists := right[id]; !exists {
			return false
		}
	}
	return true
}

func same(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	return left != "" && strings.EqualFold(left, right)
}

func sameProfile(left, right string) bool {
	canonical := func(value string) string {
		value = strings.TrimSpace(value)
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" {
			return strings.ToLower(strings.TrimRight(value, "/"))
		}
		host := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
		path := strings.TrimRight(parsed.EscapedPath(), "/")
		if host != "youtube.com" {
			path = strings.ToLower(path)
		}
		return strings.ToLower(parsed.Scheme) + "://" + host + path
	}
	left, right = canonical(left), canonical(right)
	return left != "" && left == right
}

func canonicalSet(values []string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil
		}
		value = strings.ToLower(value)
		if _, duplicate := set[value]; duplicate {
			return nil
		}
		set[value] = struct{}{}
	}
	return set
}

func historyIndex(items []HistorySnapshot) map[string]HistorySnapshot {
	index := make(map[string]HistorySnapshot, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ContentID)
		if id == "" {
			return nil
		}
		if _, duplicate := index[id]; duplicate {
			return nil
		}
		index[id] = item
	}
	return index
}

func hasVerifiedTask(tasks []TaskSnapshot, contentID string) bool {
	for _, task := range tasks {
		if task.ContentID != contentID || task.Status != "done" && task.Status != "success" {
			continue
		}
		foundRequired := false
		allVerified := true
		for _, delivery := range task.Deliveries {
			if !delivery.Required {
				continue
			}
			foundRequired = true
			if !isVerifiedSuccess(strings.ToLower(strings.TrimSpace(delivery.Status)), delivery.ReceiptVerified) {
				allVerified = false
			}
		}
		if foundRequired && allVerified {
			return true
		}
	}
	return false
}

func isVerifiedSuccess(status string, verified bool) bool {
	return verified && (status == "done" || status == "success")
}

func isInFlightState(status string) bool {
	switch status {
	case "pending", "downloading", "uploading", "cleanup_pending", "waiting", "recording", "detected", "file_ready":
		return true
	default:
		return false
	}
}

func knownTaskState(status string) bool {
	switch status {
	case "pending", "downloading", "uploading", "done", "success", "failed", "cleanup_pending", "cleaned", "canceled", "cancelled", "uncertain", "unknown", "waiting", "recording", "detected", "file_ready", "retention", "retained":
		return true
	default:
		return false
	}
}

func knownDeliveryState(status string) bool {
	switch status {
	case "pending", "uploading", "done", "failed", "unselected", "unconfigured", "waiting", "success", "uncertain", "skipped":
		return true
	default:
		return false
	}
}

func knownArchiveState(status string) bool {
	switch strings.TrimSpace(status) {
	case "discovered", "baseline", "task_pending", "task_created", "task_failed", "unrouted", "replay_cached", "legacy_seen", "legacy_completed", "legacy_retryable":
		return true
	default:
		return false
	}
}

func drainComplete(samples []DrainSample) bool {
	if len(samples) < 2 {
		return false
	}
	previous := samples[0]
	if previous.CapturedAt.IsZero() || previous.LegacyInFlight < 0 || previous.GoInFlight < 0 || previous.ActiveRecordings < 0 ||
		previous.LegacyInFlight+previous.GoInFlight+previous.ActiveRecordings != 0 {
		return false
	}
	for _, sample := range samples[1:] {
		if sample.CapturedAt.IsZero() || !sample.CapturedAt.After(previous.CapturedAt) ||
			sample.LegacyInFlight < 0 || sample.GoInFlight < 0 || sample.ActiveRecordings < 0 ||
			sample.LegacyInFlight+sample.GoInFlight+sample.ActiveRecordings != 0 {
			return false
		}
		previous = sample
	}
	return previous.CapturedAt.Sub(samples[0].CapturedAt) >= 5*time.Minute
}

func evidenceRequirements(monitor, instagram, tiktok bool) []string {
	kinds := append([]string(nil), commonEvidenceKinds...)
	if monitor {
		kinds = append(kinds, "monitor_config", "legacy_history")
	}
	if instagram {
		kinds = append(kinds, "instagram_pool_manifest", "instagram_pool_state")
	}
	if tiktok {
		kinds = append(kinds, "tiktok_legacy_state")
	}
	return kinds
}

func rollbackRequirements(monitor, instagram, tiktok bool) []string {
	kinds := append([]string(nil), commonRollbackKinds...)
	if monitor {
		kinds = append(kinds, "monitor_config", "legacy_history")
	}
	if instagram {
		kinds = append(kinds, "instagram_pool_manifest", "instagram_pool_state")
	}
	if tiktok {
		kinds = append(kinds, "tiktok_legacy_database")
	}
	return kinds
}

func requiredEvidencePresent(files []EvidenceFile, required []string) bool {
	seen := make(map[string]struct{}, len(files))
	for _, item := range files {
		kind := strings.TrimSpace(item.Kind)
		if kind == "" {
			return false
		}
		if _, duplicate := seen[kind]; duplicate {
			return false
		}
		seen[kind] = struct{}{}
	}
	for _, kind := range required {
		if _, exists := seen[kind]; !exists {
			return false
		}
	}
	return true
}

func evidenceFilesMatch(files []EvidenceFile) bool {
	for _, item := range files {
		if !filepath.IsAbs(item.Path) || len(item.SHA256) != sha256.Size*2 {
			return false
		}
		if _, err := hex.DecodeString(item.SHA256); err != nil {
			return false
		}
		file, err := os.Open(item.Path)
		if err != nil {
			return false
		}
		hasher := sha256.New()
		_, err = media.CopyStream(context.Background(), hasher, file)
		_ = file.Close()
		if err != nil || hex.EncodeToString(hasher.Sum(nil)) != strings.ToLower(item.SHA256) {
			return false
		}
	}
	return true
}

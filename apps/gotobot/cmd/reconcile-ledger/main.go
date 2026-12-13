package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
)

// SourceProbeState distinguishes file presence, missing, permission denied, and unchecked.
type SourceProbeState string

const (
	SourcePresent          SourceProbeState = "present"
	SourceMissing          SourceProbeState = "missing"
	SourcePartialMissing   SourceProbeState = "partial_missing"
	SourcePermissionDenied SourceProbeState = "permission_denied"
	SourceUnchecked        SourceProbeState = "unchecked"
)

// TargetConfigPolicy captures read-only config facts used to judge retry safety.
type TargetConfigPolicy struct {
	ConfigLoaded      bool
	DisabledPlatforms map[tasks.Platform]bool
	EnabledTargets    map[string]bool
}

// DryRunItem describes one non-settled or historical-attention task in a
// read-only ledger reconciliation pass.
type DryRunItem struct {
	TaskID            string `json:"task_id"`
	TargetID          string `json:"target_id,omitempty"`
	Platform          string `json:"platform,omitempty"`
	Category          string `json:"category"`
	TaskStatus        string `json:"task_status"`
	TargetStatus      string `json:"target_status"`
	SourceCheck       string `json:"source_check,omitempty"`
	Evidence          string `json:"evidence"`
	RecommendedAction string `json:"recommended_action"`
	Risk              string `json:"risk"`
}

// DryRunReport summarizes a read-only reconciliation scan of task-ledger.json.
type DryRunReport struct {
	DryRun       bool           `json:"dry_run"`
	ConfigLoaded bool           `json:"config_loaded"`
	TotalRecords int            `json:"total_records"`
	Counts       map[string]int `json:"counts"`
	Items        []DryRunItem   `json:"items"`
	// ForwardCleanupBackfillCandidates counts historical collector forwards that
	// the completion-time cleanup rule would schedule. This is a dry-run figure
	// only: nothing is written and no file is deleted.
	ForwardCleanupBackfillCandidates int   `json:"forward_cleanup_backfill_candidates"`
	ForwardCleanupBackfillBytes      int64 `json:"forward_cleanup_backfill_bytes"`
	// ForwardCleanupBackfillSharedCandidates counts eligible historical
	// forwards whose artifact is still referenced by a live record. They are
	// temporarily unreclaimable, so they are reported separately from the
	// records the rule could schedule right now.
	ForwardCleanupBackfillSharedCandidates int   `json:"forward_cleanup_backfill_shared_candidates"`
	ForwardCleanupBackfillSharedBytes      int64 `json:"forward_cleanup_backfill_shared_bytes"`
}

func BuildDryRunReport(records []tasks.Record, checkSource func(string) SourceProbeState) DryRunReport {
	return BuildDryRunReportWithPolicy(records, checkSource, TargetConfigPolicy{})
}

func BuildDryRunReportWithPolicy(records []tasks.Record, checkSource func(string) SourceProbeState, policy TargetConfigPolicy) DryRunReport {
	if checkSource == nil {
		checkSource = probeLocalSource
	}
	report := DryRunReport{
		DryRun:       true,
		ConfigLoaded: policy.ConfigLoaded,
		TotalRecords: len(records),
		Counts:       make(map[string]int),
	}
	for _, rec := range records {
		report.Counts["status:"+string(rec.Status)]++
		items := classifyRecord(rec, checkSource, policy)
		for _, item := range items {
			report.Counts["category:"+item.Category]++
			report.Items = append(report.Items, item)
		}
	}
	return report
}

// ApplyForwardCleanupBackfill attaches the read-only forward-cleanup backfill
// dry-run summary to a report. It never mutates the ledger or the filesystem.
func ApplyForwardCleanupBackfill(report *DryRunReport, ledger *tasks.Ledger) {
	if report == nil || ledger == nil {
		return
	}
	stat := ledger.ScanForwardCleanupBackfillCandidates()
	report.ForwardCleanupBackfillCandidates = stat.Count
	report.ForwardCleanupBackfillBytes = stat.Bytes
	report.ForwardCleanupBackfillSharedCandidates = stat.SharedCount
	report.ForwardCleanupBackfillSharedBytes = stat.SharedBytes
}

func probeLocalSource(path string) SourceProbeState {
	if strings.TrimSpace(path) == "" {
		return SourceUnchecked
	}
	_, err := os.Stat(path)
	if err == nil {
		return SourcePresent
	}
	if errors.Is(err, os.ErrPermission) {
		return SourcePermissionDenied
	}
	if errors.Is(err, os.ErrNotExist) {
		return SourceMissing
	}
	return SourceUnchecked
}

func aggregateSourceState(paths []string, checkSource func(string) SourceProbeState) SourceProbeState {
	if len(paths) == 0 {
		return SourceUnchecked
	}
	var presentCount, missingCount, deniedCount, uncheckedCount int
	for _, p := range paths {
		switch checkSource(p) {
		case SourcePresent:
			presentCount++
		case SourceMissing:
			missingCount++
		case SourcePermissionDenied:
			deniedCount++
		default:
			uncheckedCount++
		}
	}
	if deniedCount > 0 {
		return SourcePermissionDenied
	}
	if uncheckedCount > 0 && presentCount == 0 && missingCount == 0 {
		return SourceUnchecked
	}
	if presentCount == len(paths) {
		return SourcePresent
	}
	if presentCount > 0 {
		return SourcePartialMissing
	}
	if missingCount == len(paths) {
		return SourceMissing
	}
	return SourceUnchecked
}

func classifyRecord(rec tasks.Record, checkSource func(string) SourceProbeState, policy TargetConfigPolicy) []DryRunItem {
	var out []DryRunItem

	// 1. Pending/retryable or MANUAL Bilibili collection (even if task status is cleaned).
	for _, d := range rec.Deliveries {
		if d.Platform != tasks.PlatformBilibili {
			continue
		}
		colStatus := strings.ToUpper(strings.TrimSpace(d.CollectionStatus))
		if d.VerifiedBilibiliReceipt() && strings.TrimSpace(d.SeasonID) != "" {
			if colStatus == "" || colStatus == "PENDING" || colStatus == "RETRY" {
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          string(d.Platform),
					Category:          "pending_collection",
					TaskStatus:        string(rec.Status),
					TargetStatus:      "done/collection_" + strings.ToLower(firstNonEmpty(colStatus, "pending")),
					Evidence:          fmt.Sprintf("verified Bilibili BV=%s season_id=%s", d.ExternalID, d.SeasonID),
					RecommendedAction: "let collection reconciler add BV to season without re-uploading",
					Risk:              "low",
				})
			} else if colStatus == "MANUAL" {
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          string(d.Platform),
					Category:          "manual_collection",
					TaskStatus:        string(rec.Status),
					TargetStatus:      "done/collection_manual",
					Evidence:          fmt.Sprintf("verified Bilibili BV=%s season_id=%s reached max attempts", d.ExternalID, d.SeasonID),
					RecommendedAction: "add BV to Bilibili season manually without re-uploading",
					Risk:              "low",
				})
			}
		}
	}

	// 2. Download failed before delivery.
	if rec.Status != tasks.StatusCleaned && rec.FailedBeforeDelivery() {
		out = append(out, DryRunItem{
			TaskID:            rec.ID,
			Category:          "download_failed",
			TaskStatus:        string(rec.Status),
			TargetStatus:      "failed_before_delivery",
			SourceCheck:       string(SourceMissing),
			Evidence:          sanitizeEvidence(rec.Error, 120),
			RecommendedAction: "re-check source URL availability before manual retry; do not auto-replay",
			Risk:              "medium",
		})
		return out
	}

	sourceState := aggregateSourceState(rec.ArtifactPaths, checkSource)
	hasSuccess := rec.SuccessfulDeliveryCount() > 0
	hasUncertainSibling := rec.UncertainDeliveryCount() > 0

	for _, d := range rec.Deliveries {
		platform := string(d.Platform)
		if platform == "" {
			platform = string(tasks.PlatformTelegram)
		}
		switch d.Status {
		case tasks.DeliveryUncertain:
			cat := "uncertain_delivery"
			action := "inspect remote target manually before any retry or cleanup"
			if d.Platform == tasks.PlatformBilibili && tasks.ValidBVID(d.ExternalID) {
				cat = "candidate_bvid_unverified"
				action = "run read-only biliup show on candidate BV to verify archive state without re-uploading"
			}
			out = append(out, DryRunItem{
				TaskID:            rec.ID,
				TargetID:          d.TargetID,
				Platform:          platform,
				Category:          cat,
				TaskStatus:        string(rec.Status),
				TargetStatus:      platform + ":" + string(d.Status),
				SourceCheck:       string(sourceState),
				Evidence:          fmt.Sprintf("external_id=%s err=%s", d.ExternalID, sanitizeEvidence(d.Error, 100)),
				RecommendedAction: action,
				Risk:              "high",
			})
		case tasks.DeliveryDone, tasks.DeliverySuccess:
			if d.Platform == tasks.PlatformBilibili && !d.VerifiedBilibiliReceipt() {
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "candidate_bvid_unverified",
					TaskStatus:        string(rec.Status),
					TargetStatus:      "bilibili:unverified_done",
					SourceCheck:       string(sourceState),
					Evidence:          fmt.Sprintf("external_id=%s remote_state=%s", d.ExternalID, d.RemoteState),
					RecommendedAction: "reconcile via read-only biliup show; do not treat candidate BV as verified receipt",
					Risk:              "medium",
				})
			}
		case tasks.DeliveryFailed:
			if rec.Status == tasks.StatusCleaned {
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "cleaned_failed_delivery",
					TaskStatus:        string(rec.Status),
					TargetStatus:      platform + ":failed_after_cleanup",
					SourceCheck:       string(sourceState),
					Evidence:          sanitizeEvidence(d.Error, 100),
					RecommendedAction: "media cleaned; verify historical state before any manual action",
					Risk:              "medium",
				})
				continue
			}
			if policy.ConfigLoaded && isTargetDisabled(d, policy) {
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "disabled_target_failed",
					TaskStatus:        string(rec.Status),
					TargetStatus:      platform + ":failed_target_disabled",
					SourceCheck:       string(sourceState),
					Evidence:          sanitizeEvidence(d.Error, 100),
					RecommendedAction: "target disabled in config; settle via operator AbandonDelivery and preserve original error",
					Risk:              "low",
				})
				continue
			}
			switch sourceState {
			case SourceMissing, SourcePartialMissing:
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "source_missing",
					TaskStatus:        string(rec.Status),
					TargetStatus:      platform + ":failed_" + string(sourceState),
					SourceCheck:       string(sourceState),
					Evidence:          fmt.Sprintf("artifact check=%s err=%s", sourceState, sanitizeEvidence(d.Error, 80)),
					RecommendedAction: "do not retry; retain record or explicitly abandon if source is unrecoverable",
					Risk:              "medium",
				})
			case SourcePermissionDenied:
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "source_permission_denied",
					TaskStatus:        string(rec.Status),
					TargetStatus:      platform + ":failed_permission_denied",
					SourceCheck:       string(sourceState),
					Evidence:          sanitizeEvidence(d.Error, 100),
					RecommendedAction: "fix filesystem permissions and re-run dry-run check before retry",
					Risk:              "medium",
				})
			case SourceUnchecked:
				out = append(out, DryRunItem{
					TaskID:            rec.ID,
					TargetID:          d.TargetID,
					Platform:          platform,
					Category:          "source_unchecked",
					TaskStatus:        string(rec.Status),
					TargetStatus:      platform + ":failed_source_unchecked",
					SourceCheck:       string(sourceState),
					Evidence:          sanitizeEvidence(d.Error, 100),
					RecommendedAction: "verify source media existence before considering retry",
					Risk:              "medium",
				})
			default: // SourcePresent
				if hasUncertainSibling {
					out = append(out, DryRunItem{
						TaskID:            rec.ID,
						TargetID:          d.TargetID,
						Platform:          platform,
						Category:          "blocked_by_uncertain_sibling",
						TaskStatus:        string(rec.Status),
						TargetStatus:      platform + ":failed_with_uncertain_sibling",
						SourceCheck:       string(sourceState),
						Evidence:          sanitizeEvidence(d.Error, 100),
						RecommendedAction: "reconcile uncertain sibling target first; do not retry whole task",
						Risk:              "high",
					})
				} else if hasSuccess {
					action := "retry only the failed target or explicitly abandon it"
					if !policy.ConfigLoaded {
						action += " (verify target enabled in config first)"
					}
					out = append(out, DryRunItem{
						TaskID:            rec.ID,
						TargetID:          d.TargetID,
						Platform:          platform,
						Category:          "partial_success",
						TaskStatus:        string(rec.Status),
						TargetStatus:      platform + ":failed_with_sibling_success",
						SourceCheck:       string(sourceState),
						Evidence:          sanitizeEvidence(d.Error, 100),
						RecommendedAction: action,
						Risk:              "medium",
					})
				} else {
					action := "eligible for operator-approved single-target retry"
					if !policy.ConfigLoaded {
						action = "source present; verify target enabled in config before operator-approved retry"
					}
					out = append(out, DryRunItem{
						TaskID:            rec.ID,
						TargetID:          d.TargetID,
						Platform:          platform,
						Category:          "safe_retryable",
						TaskStatus:        string(rec.Status),
						TargetStatus:      platform + ":failed",
						SourceCheck:       string(sourceState),
						Evidence:          sanitizeEvidence(d.Error, 100),
						RecommendedAction: action,
						Risk:              "low",
					})
				}
			}
		}
	}
	return out
}

func isTargetDisabled(d tasks.Delivery, policy TargetConfigPolicy) bool {
	if policy.DisabledPlatforms != nil && policy.DisabledPlatforms[d.Platform] {
		return true
	}
	if policy.EnabledTargets != nil && strings.TrimSpace(d.TargetID) != "" {
		enabled, known := policy.EnabledTargets[d.TargetID]
		if known && !enabled {
			return true
		}
	}
	return false
}

var (
	secretKVPattern   = regexp.MustCompile(`(?i)\b(token|sessdata|bili_jct|dedeuserid|cookie|password|secret|authorization|sign|api[_-]?key)\s*[:=]\s*[^\s,;]+`)
	bearerPattern     = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`)
	windowsPathPrefix = regexp.MustCompile(`[A-Za-z]:\\[^\s"']+`)
	unixHomePath      = regexp.MustCompile(`/(?:root|home|opt|var|tmp|Users)/[^\s"']+`)
)

func sanitizeEvidence(raw string, max int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = secretKVPattern.ReplaceAllString(s, "$1=[REDACTED]")
	s = bearerPattern.ReplaceAllString(s, "Bearer [REDACTED]")
	s = windowsPathPrefix.ReplaceAllStringFunc(s, func(p string) string {
		return "<path>/" + filepath.Base(p)
	})
	s = unixHomePath.ReplaceAllStringFunc(s, func(p string) string {
		return "<path>/" + filepath.Base(p)
	})
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func loadPolicyFromConfig(configPath string) (TargetConfigPolicy, error) {
	configPath = strings.TrimSpace(configPath)
	if configPath == "" {
		return TargetConfigPolicy{}, nil
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return TargetConfigPolicy{}, err
	}
	policy := TargetConfigPolicy{
		ConfigLoaded: true,
		DisabledPlatforms: map[tasks.Platform]bool{
			tasks.PlatformAcfun: !cfg.Y2AAcfunEnabled && strings.TrimSpace(cfg.AcfunUploaderPath) == "",
		},
		EnabledTargets: make(map[string]bool),
	}
	return policy, nil
}

func main() {
	ledgerPath := flag.String("ledger", "", "path to task-ledger.json (read-only)")
	configPath := flag.String("config", "", "optional path to config.yaml (read-only)")
	flag.Parse()
	if strings.TrimSpace(*ledgerPath) == "" {
		fmt.Fprintln(os.Stderr, "usage: reconcile-ledger -ledger <path> [-config <path>]")
		os.Exit(2)
	}
	info, err := os.Stat(*ledgerPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat ledger: %v\n", err)
		os.Exit(1)
	}
	if info.IsDir() || info.Size() == 0 {
		fmt.Fprintf(os.Stderr, "ledger path %q is a directory or empty\n", *ledgerPath)
		os.Exit(1)
	}
	policy, err := loadPolicyFromConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	ledger, err := tasks.NewLedger(*ledgerPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load ledger: %v\n", err)
		os.Exit(1)
	}
	report := BuildDryRunReportWithPolicy(ledger.Records(), nil, policy)
	ApplyForwardCleanupBackfill(&report, ledger)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "encode report: %v\n", err)
		os.Exit(1)
	}
}

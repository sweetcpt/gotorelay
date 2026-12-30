// Package mcpdiag contains the narrow, transport-agnostic diagnostic contract.
// It accepts untrusted error/log text only through SafeSummary/ClassifyError;
// callers must never expose raw log lines, paths, argv, env or credentials.
package mcpdiag

import (
	"runtime"
	"sort"
	"strings"
	"time"
)

const MaxSummaryRunes = 240

type LogSource struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	Freshness string `json:"freshness"`
	Detail    string `json:"detail,omitempty"`
}

type LogEntry struct {
	At             time.Time `json:"at"`
	EventID        string    `json:"event_id"`
	CorrelationID  string    `json:"correlation_id"`
	Source         string    `json:"source"`
	Module         string    `json:"module"`
	Stage          string    `json:"stage,omitempty"`
	Level          string    `json:"level"`
	Status         string    `json:"status"`
	Platform       string    `json:"platform,omitempty"`
	TaskID         string    `json:"task_id,omitempty"`
	SourceAlias    string    `json:"source_alias,omitempty"`
	OperationID    string    `json:"operation_id,omitempty"`
	ErrorCode      string    `json:"error_code,omitempty"`
	ErrorCategory  string    `json:"error_category,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	Retryable      bool      `json:"retryable"`
	RuntimeCommit  string    `json:"runtime_commit"`
	ReleaseID      string    `json:"release_id"`
	ArtifactSHA256 string    `json:"artifact_sha256"`
}

type ErrorBucket struct {
	ErrorCode string    `json:"error_code"`
	Module    string    `json:"module"`
	Stage     string    `json:"stage,omitempty"`
	Count     int       `json:"count"`
	FirstAt   time.Time `json:"first_at"`
	LastAt    time.Time `json:"last_at"`
}

type Fact struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Diagnosis struct {
	Kind             string     `json:"kind"`
	Subject          string     `json:"subject"`
	Status           string     `json:"status"`
	CorrelationID    string     `json:"correlation_id"`
	ObservedAt       time.Time  `json:"observed_at"`
	EvidenceComplete bool       `json:"evidence_complete"`
	Facts            []Fact     `json:"facts"`
	PossibleCauses   []string   `json:"possible_causes"`
	SuggestedChecks  []string   `json:"suggested_checks"`
	Related          []LogEntry `json:"related"`
	Missing          []string   `json:"missing,omitempty"`
}

type ComponentVersion struct {
	Component       string    `json:"component"`
	ParentComponent string    `json:"parent_component,omitempty"`
	State           string    `json:"state"`
	Version         string    `json:"version"`
	Commit          string    `json:"commit"`
	Modified        *bool     `json:"modified,omitempty"`
	ReleaseID       string    `json:"release_id"`
	ArtifactSHA256  string    `json:"artifact_sha256"`
	Source          string    `json:"source"`
	ObservedAt      time.Time `json:"observed_at"`
}

type ReleaseStatus struct {
	State          string             `json:"state"`
	Version        string             `json:"version"`
	RuntimeCommit  string             `json:"runtime_commit"`
	ReleaseID      string             `json:"release_id"`
	ArtifactSHA256 string             `json:"artifact_sha256"`
	ManifestState  string             `json:"manifest_state"`
	Components     []ComponentVersion `json:"components"`
	Missing        []string           `json:"missing"`
	ObservedAt     time.Time          `json:"observed_at"`
}

// SafeSummary emits only fixed, classified descriptions. Arbitrary upstream
// strings can contain short opaque secrets and instructions that no regex
// can reliably identify. Never return a substring of the raw message.
func SafeSummary(raw string) string {
	return SummaryForCode(ClassifyError(raw))
}

func SummaryForCode(code string) string {
	switch code {
	case "":
		return ""
	case "http_401", "http_403", "credential_missing", "scoped_media_auth_required", "scoped_media_cookie_unavailable", "scoped_media_access_denied":
		return "Authentication or access evidence; raw details withheld."
	case "http_429", "rate_limited", "scoped_media_rate_limited", "scoped_media_session_blocked", "scoped_media_risk_stop":
		return "Rate limit, session block or risk stop; raw details withheld."
	case "http_5xx", "timeout", "scoped_media_timeout":
		return "Upstream failure or timeout; raw details withheld."
	case "file_missing", "scoped_media_storage_unavailable":
		return "Storage or artifact unavailable; raw details withheld."
	case "download_interrupted":
		return "Download interrupted before delivery; raw details withheld."
	case "download_failed", "media_download_failed", "scoped_media_extraction_failed", "scoped_media_no_supported_media", "scoped_media_size_limit", "scoped_media_invalid_output", "scoped_media_invalid_video", "scoped_media_invalid_image", "scoped_media_unsupported_format", "scoped_media_source_changed":
		return "Media extraction, validation or source check failed; raw details withheld."
	case "scoped_media_isolation_unavailable", "scoped_media_proxy_unavailable", "scoped_media_session_unavailable":
		return "Required scoped execution boundary unavailable; raw details withheld."
	case "upload_failed", "delivery_failed", "replay_delivery_failed":
		return "Delivery failed; raw details withheld."
	case "legacy_import_failed", "legacy_import_unverified":
		return "Historical import evidence is not a live target receipt; reconcile before any retry."
	case "queue_dispatch_failed":
		return "Queue dispatch failed; retry follows persisted backoff, not the task retry budget."
	case "retry_schedule_failed":
		return "Retry scheduling failed; inspect the durable queue reservation."
	case "retry_exhausted":
		return "Task retry budget exhausted; raw details withheld."
	case "cleanup_failed", "cleanup_quarantined", "fingerprint_mismatch":
		return "Artifact cleanup or fingerprint evidence requires review; raw details withheld."
	case "stale_generation":
		return "A stale queue generation was ignored; verify the current durable generation."
	case "interrupted", "uncertain_delivery", "execution_outcome_unknown":
		return "Execution outcome uncertain; do not blindly retry."
	case "source_failure":
		return "Source operation failed; its cause is not safely classified. Use the source alias, module, stage and retryability fields to narrow it."
	case "business_gate_rejected", "task_submission_failed":
		return "Submission or business gate failed; raw details withheld."
	default:
		return "Unclassified diagnostic message; raw details withheld."
	}
}

func ClassifyError(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ""
	}
	// Historical imports must be classified before generic "upload failed"
	// matching; otherwise an old sender's failure looks like a live retryable
	// delivery and can be replayed by mistake.
	if strings.Contains(v, "legacy_") {
		if strings.Contains(v, "pending_verification") || strings.Contains(v, "unverified") ||
			strings.Contains(v, "receipt") || strings.Contains(v, "mismatch") {
			return "legacy_import_unverified"
		}
		if strings.Contains(v, "fail") || strings.Contains(v, "error") {
			return "legacy_import_failed"
		}
		return "legacy_import_unverified"
	}
	// Queue/cleanup failures have their own infrastructure meaning and must not
	// be merged into a task-level upload/download failure.
	switch {
	case strings.Contains(v, "fingerprint") && (strings.Contains(v, "mismatch") || strings.Contains(v, "conflict")):
		return "fingerprint_mismatch"
	case strings.Contains(v, "quarantin"):
		return "cleanup_quarantined"
	case strings.Contains(v, "stale") && strings.Contains(v, "generation"):
		return "stale_generation"
	case (strings.Contains(v, "dispatch") || strings.Contains(v, "enqueue")) &&
		(strings.Contains(v, "fail") || strings.Contains(v, "error") || strings.Contains(v, "unavailable") ||
			strings.Contains(v, "refused") || strings.Contains(v, "timeout")):
		return "queue_dispatch_failed"
	case strings.Contains(v, "retry") &&
		(strings.Contains(v, "schedule") || strings.Contains(v, "queue")):
		return "retry_schedule_failed"
	case strings.Contains(v, "retry") &&
		(strings.Contains(v, "exhaust") || strings.Contains(v, "limit")):
		return "retry_exhausted"
	case strings.Contains(v, "cleanup") && (strings.Contains(v, "fail") || strings.Contains(v, "error")):
		return "cleanup_failed"
	}
	known := []string{
		"scoped_media_auth_required", "scoped_media_rate_limited", "scoped_media_risk_stop", "scoped_media_source_changed", "scoped_media_no_supported_media", "scoped_media_size_limit", "scoped_media_timeout", "scoped_media_session_blocked", "scoped_media_access_denied", "scoped_media_extraction_failed", "scoped_media_isolation_unavailable", "scoped_media_cookie_unavailable", "scoped_media_session_unavailable", "scoped_media_proxy_unavailable", "scoped_media_storage_unavailable", "scoped_media_invalid_output", "scoped_media_invalid_video", "scoped_media_invalid_image", "scoped_media_unsupported_format",
		"story_unconfirmed",
		"http_401", "http_403", "http_429", "http_5xx", "timeout", "rate_limited",
		"credential_missing", "file_missing", "download_interrupted", "download_failed", "media_download_failed",
		"upload_failed", "task_submission_failed", "delivery_failed", "replay_delivery_failed",
		"interrupted", "uncertain_delivery", "execution_outcome_unknown", "business_gate_rejected",
	}
	for _, code := range known {
		if v == code || strings.Contains(v, code) {
			return code
		}
	}
	switch {
	case strings.Contains(v, "401"):
		return "http_401"
	case strings.Contains(v, "403"):
		return "http_403"
	case strings.Contains(v, "429") || strings.Contains(v, "rate limit") || strings.Contains(v, "too many requests"):
		return "http_429"
	case strings.Contains(v, "500") || strings.Contains(v, "502") || strings.Contains(v, "503") || strings.Contains(v, "504"):
		return "http_5xx"
	case strings.Contains(v, "timeout") || strings.Contains(v, "deadline exceeded"):
		return "timeout"
	case strings.Contains(v, "credential") || strings.Contains(v, "cookie") && strings.Contains(v, "missing"):
		return "credential_missing"
	case strings.Contains(v, "file") && (strings.Contains(v, "missing") || strings.Contains(v, "not found")):
		return "file_missing"
	case strings.Contains(v, "download") && (strings.Contains(v, "fail") || strings.Contains(v, "error")):
		return "download_failed"
	case strings.Contains(v, "upload") && (strings.Contains(v, "fail") || strings.Contains(v, "error")):
		return "upload_failed"
	case strings.Contains(v, "uncertain") || strings.Contains(v, "interrupted"):
		return "uncertain_delivery"
	default:
		return "source_failure"
	}
}

func Level(status, errorCode string) string {
	v := strings.ToLower(strings.TrimSpace(status))
	if errorCode == "story_unconfirmed" {
		return "warning"
	}
	if errorCode != "" || v == "failed" || v == "error" || v == "blocked" || v == "timeout" || v == "uncertain" {
		return "error"
	}
	if v == "warning" || v == "warn" || v == "retrying" || v == "paused" {
		return "warning"
	}
	return "info"
}

func Retryable(code string) bool {
	switch code {
	case "http_5xx", "timeout", "download_failed", "upload_failed", "scoped_media_timeout":
		return true
	case "queue_dispatch_failed", "retry_schedule_failed":
		// These are infrastructure rescheduling paths, not permission to
		// replay a delivery target. The ledger still decides target retries.
		return true
	default:
		return false
	}
}

func ErrorCategory(code string) string {
	switch code {
	case "http_429", "rate_limited", "scoped_media_rate_limited", "scoped_media_session_blocked", "scoped_media_risk_stop":
		return "external_rate_limit_or_risk_stop"
	case "uncertain_delivery", "execution_outcome_unknown", "interrupted":
		return "outcome_uncertain"
	case "delivery_failed", "upload_failed", "replay_delivery_failed":
		return "business_delivery_failure"
	case "source_failure":
		return "unclassified_source_failure"
	case "story_unconfirmed":
		return "source_status_unconfirmed"
	case "":
		return ""
	default:
		return "classified_operational_failure"
	}
}

func CauseAndChecks(codes []string) ([]string, []string) {
	seenCause, seenCheck := map[string]bool{}, map[string]bool{}
	causes, checks := []string{}, []string{}
	add := func(code string) {
		var cause, check string
		switch code {
		case "http_401", "http_403", "credential_missing", "scoped_media_auth_required", "scoped_media_cookie_unavailable", "scoped_media_access_denied":
			cause, check = "authentication_or_access_rejected", "verify_configured_credential_health"
		case "http_429", "rate_limited", "scoped_media_rate_limited", "scoped_media_session_blocked", "scoped_media_risk_stop":
			cause, check = "upstream_rate_limit_or_cooldown", "verify_source_cooldown_and_next_allowed_at"
		case "timeout", "http_5xx", "scoped_media_timeout":
			cause, check = "upstream_or_network_failure", "compare_recent_source_failures_before_retrying"
		case "source_failure":
			cause, check = "source_failure_unclassified", "inspect_source_platform_module_stage_and_retryability"
		case "story_unconfirmed":
			cause, check = "instagram_story_status_unconfirmed", "verify_instagram_story_provider_and_session"
		case "file_missing", "scoped_media_storage_unavailable":
			cause, check = "artifact_missing_or_cleanup_race", "verify_artifact_state_and_cleanup_evidence"
		case "download_interrupted":
			cause, check = "media_download_interrupted", "verify_download_context_and_queue_state"
		case "download_failed", "media_download_failed", "scoped_media_extraction_failed", "scoped_media_no_supported_media", "scoped_media_size_limit", "scoped_media_invalid_output", "scoped_media_invalid_video", "scoped_media_invalid_image", "scoped_media_unsupported_format", "scoped_media_source_changed":
			cause, check = "media_download_stage_failed", "verify_download_event_and_source_state"
		case "scoped_media_isolation_unavailable", "scoped_media_proxy_unavailable", "scoped_media_session_unavailable":
			cause, check = "scoped_execution_boundary_unavailable", "verify_isolation_proxy_and_session_availability"
		case "upload_failed", "delivery_failed", "replay_delivery_failed":
			cause, check = "delivery_stage_failed", "verify_per_target_receipts_and_account_state"
		case "legacy_import_failed", "legacy_import_unverified":
			cause, check = "legacy_import_evidence_not_live_receipt", "reconcile_legacy_archive_and_ledger_before_retry"
		case "queue_dispatch_failed":
			cause, check = "queue_dispatch_or_backend_failure", "verify_queue_backend_health_and_dispatch_backoff"
		case "retry_schedule_failed":
			cause, check = "retry_scheduling_failed", "verify_retry_queue_and_ledger_reservation"
		case "retry_exhausted":
			cause, check = "retry_budget_exhausted", "inspect_terminal_failure_and_artifact_retention"
		case "cleanup_failed":
			cause, check = "artifact_cleanup_failed", "inspect_cleanup_attempts_and_artifact_state"
		case "cleanup_quarantined", "fingerprint_mismatch":
			cause, check = "artifact_cleanup_evidence_conflict", "review_artifact_fingerprint_and_cleanup_gate"
		case "stale_generation":
			cause, check = "stale_queue_generation", "verify_current_generation_before_any_replay"
		case "uncertain_delivery", "execution_outcome_unknown", "interrupted":
			cause, check = "execution_outcome_uncertain", "read_existing_operation_or_receipt_before_any_retry"
		case "business_gate_rejected", "task_submission_failed":
			cause, check = "business_policy_blocked_operation", "verify_current_policy_revision_and_gate_state"
		}
		if cause != "" && !seenCause[cause] {
			seenCause[cause] = true
			causes = append(causes, cause)
		}
		if check != "" && !seenCheck[check] {
			seenCheck[check] = true
			checks = append(checks, check)
		}
	}
	for _, code := range codes {
		add(code)
	}
	sort.Strings(causes)
	sort.Strings(checks)
	return causes, checks
}

// RuntimeComponentVersion reads Go's embedded build metadata. Missing VCS or
// release-manifest fields remain explicit unknowns; they are never inferred.
func RuntimeComponentVersion(component string) ComponentVersion {
	now := time.Now().UTC()
	out := ComponentVersion{Component: component, State: "available", Version: "unknown", Commit: "unknown", ReleaseID: "unknown", ArtifactSHA256: "unknown", Source: "go_build_info", ObservedAt: now}
	if component == "monitor" {
		return runtimeMonitorVersion()
	}
	if component == "showroom" || component == "qqlink" {
		return EmbeddedComponentVersion(component, RuntimeComponentVersion("gotobot"))
	}
	path, bi, ok := runtimeBuildInfo(component)
	if !ok {
		out.State = "unavailable"
		out.Source = "binary_or_build_info_unavailable"
		return out
	}
	for _, setting := range bi.Settings {
		switch setting.Key {
		case "vcs.revision":
			if commitPattern.MatchString(setting.Value) {
				out.Commit = setting.Value
			}
		case "vcs.modified":
			v := strings.EqualFold(setting.Value, "true")
			out.Modified = &v
		}
	}
	evidence := runtimeBinaryEvidence(component, path, bi)
	out.ReleaseID, out.ArtifactSHA256 = evidence.ReleaseID, evidence.SHA256
	if evidence.State == "verified" {
		out.State, out.Version, out.Commit = "verified", evidence.Version, out.Commit
		out.Source = "go_build_info+verified_release_manifest"
	} else if evidence.State == "invalid" {
		out.State = "mismatch"
	}
	return out
}

func RuntimeReleaseStatus(component string) ReleaseStatus {
	v := RuntimeComponentVersion(component)
	missing := []string{}
	if v.Commit == "unknown" {
		missing = append(missing, "runtime_commit")
	}
	if v.ReleaseID == "unknown" {
		missing = append(missing, "release_id")
	}
	if v.Version == "unknown" {
		missing = append(missing, "release_version")
	}
	if v.ArtifactSHA256 == "unknown" {
		missing = append(missing, "artifact_sha256")
	}
	evidence := runtimeReleaseEvidence(v.Commit, v.Modified)
	state := "partial"
	if evidence.State == "verified" && len(missing) == 0 {
		state = "verified"
	} else if evidence.State == "invalid" {
		state = "mismatch"
	}
	if evidence.State != "verified" {
		missing = append(missing, "verified_release_manifest")
	}
	return ReleaseStatus{State: state, Version: v.Version, RuntimeCommit: v.Commit, ReleaseID: v.ReleaseID, ArtifactSHA256: v.ArtifactSHA256, ManifestState: evidence.State, Components: []ComponentVersion{v, {Component: "go-runtime", State: "available", Version: runtime.Version(), Commit: "n/a", ReleaseID: "n/a", ArtifactSHA256: "n/a", Source: "runtime.Version", ObservedAt: v.ObservedAt}}, Missing: missing, ObservedAt: v.ObservedAt}
}

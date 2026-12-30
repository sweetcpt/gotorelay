package mcpdiag

import (
	"strings"
	"testing"
)

func TestLegacyQueueAndCleanupClassification(t *testing.T) {
	cases := []struct {
		raw       string
		want      string
		retryable bool
	}{
		{"legacy_upload_failed", "legacy_import_failed", false},
		{"legacy_delivery_receipt_unverified", "legacy_import_unverified", false},
		{"legacy_pending_verification", "legacy_import_unverified", false},
		{"queue enqueue failed: connection refused", "queue_dispatch_failed", true},
		{"redis dispatch failed", "queue_dispatch_failed", true},
		{"retry schedule failed", "retry_schedule_failed", true},
		{"retry budget exhausted", "retry_exhausted", false},
		{"cleanup failed after artifact removal", "cleanup_failed", false},
		{"cleanup blocked by fingerprint mismatch", "fingerprint_mismatch", false},
		{"artifact was quarantined", "cleanup_quarantined", false},
		{"stale queue generation ignored", "stale_generation", false},
		{"HTTP 429 too many requests", "http_429", false},
	}
	for _, tc := range cases {
		if got := ClassifyError(tc.raw); got != tc.want {
			t.Errorf("ClassifyError(%q)=%q want %q", tc.raw, got, tc.want)
		}
		if got := Retryable(tc.want); got != tc.retryable {
			t.Errorf("Retryable(%q)=%t want %t", tc.want, got, tc.retryable)
		}
	}
}

func TestSafeErrorCategoriesSeparatePlatformAndBusinessFailures(t *testing.T) {
	cases := map[string]string{
		"source_failure":     "unclassified_source_failure",
		"http_429":           "external_rate_limit_or_risk_stop",
		"delivery_failed":    "business_delivery_failure",
		"uncertain_delivery": "outcome_uncertain",
	}
	for code, want := range cases {
		if got := ErrorCategory(code); got != want {
			t.Errorf("ErrorCategory(%q)=%q want %q", code, got, want)
		}
	}
	if strings.Contains(SafeSummary("source_failure"), "source_failure") {
		t.Fatal("safe summary exposed internal code instead of diagnosis guidance")
	}
}

func TestCauseAndChecksForLegacyQueueAndInteraction(t *testing.T) {
	causes, checks := CauseAndChecks([]string{
		"uncertain_delivery", "legacy_import_unverified", "queue_dispatch_failed", "cleanup_failed",
	})
	for _, want := range []string{
		"execution_outcome_uncertain",
		"legacy_import_evidence_not_live_receipt",
		"queue_dispatch_or_backend_failure",
		"artifact_cleanup_failed",
	} {
		if !containsString(causes, want) {
			t.Errorf("missing cause %q in %v", want, causes)
		}
	}
	for _, want := range []string{
		"read_existing_operation_or_receipt_before_any_retry",
		"reconcile_legacy_archive_and_ledger_before_retry",
		"verify_queue_backend_health_and_dispatch_backoff",
		"inspect_cleanup_attempts_and_artifact_state",
	} {
		if !containsString(checks, want) {
			t.Errorf("missing check %q in %v", want, checks)
		}
	}
	for _, cause := range causes {
		if strings.Contains(strings.ToLower(cause), "secret") {
			t.Fatalf("cause leaked raw text: %q", cause)
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

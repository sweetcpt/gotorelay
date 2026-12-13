package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestBuildDryRunReportClassifiesAllCategories(t *testing.T) {
	now := time.Now().UTC()
	records := []tasks.Record{
		{
			ID: "dl-fail", Status: tasks.StatusFailed, Error: "yt-dlp 404",
			Task:       tasks.Task{ID: "dl-fail", Kind: tasks.KindGet, URL: "https://example.test/1", Status: tasks.StatusFailed},
			Deliveries: []tasks.Delivery{{TargetID: "tg:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryPending}},
		},
		{
			ID: "bili-unverified", Status: tasks.StatusDone,
			Task: tasks.Task{ID: "bili-unverified", Kind: tasks.KindForward, Status: tasks.StatusDone},
			Deliveries: []tasks.Delivery{{
				TargetID: "bili:1", Platform: tasks.PlatformBilibili, Status: tasks.DeliveryDone, ExternalID: "BV1xx411c7mD",
			}},
		},
		{
			ID: "acfun-disabled", Status: tasks.StatusDone,
			Task: tasks.Task{ID: "acfun-disabled", Kind: tasks.KindForward, Status: tasks.StatusDone},
			Deliveries: []tasks.Delivery{
				{TargetID: "tg:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryDone, ExternalID: "msg-1"},
				{TargetID: "acfun:1", Platform: tasks.PlatformAcfun, Status: tasks.DeliveryFailed, Error: "sms required"},
			},
		},
		{
			ID: "src-missing", Status: tasks.StatusDone, ArtifactPaths: []string{"/missing/video.mp4"},
			Task:       tasks.Task{ID: "src-missing", Kind: tasks.KindForward, Status: tasks.StatusDone},
			Deliveries: []tasks.Delivery{{TargetID: "tg:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryFailed, Error: "timeout"}},
		},
		{
			ID: "src-partial", Status: tasks.StatusDone, ArtifactPaths: []string{"/present/video.mp4", "/missing/part2.mp4"},
			Task:       tasks.Task{ID: "src-partial", Kind: tasks.KindForward, Status: tasks.StatusDone},
			Deliveries: []tasks.Delivery{{TargetID: "tg:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryFailed, Error: "timeout"}},
		},
		{
			ID: "safe-retry", Status: tasks.StatusFailed, ArtifactPaths: []string{"/present/video.mp4"},
			Task:       tasks.Task{ID: "safe-retry", Kind: tasks.KindForward, Status: tasks.StatusFailed},
			Deliveries: []tasks.Delivery{{TargetID: "tg:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryFailed, Error: "flood wait"}},
		},
		{
			ID: "pending-col", Status: tasks.StatusCleaned,
			Task: tasks.Task{ID: "pending-col", Kind: tasks.KindForward, Status: tasks.StatusCleaned},
			Deliveries: []tasks.Delivery{{
				TargetID: "bili:1", Platform: tasks.PlatformBilibili, Status: tasks.DeliveryDone,
				ExternalID: "BV1xx411c7mD", ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD",
				RemoteState: "0", ReceiptVerifiedAt: now, SeasonID: "9000011", CollectionStatus: "RETRY",
			}},
		},
		{
			ID: "manual-col", Status: tasks.StatusCleaned,
			Task: tasks.Task{ID: "manual-col", Kind: tasks.KindForward, Status: tasks.StatusCleaned},
			Deliveries: []tasks.Delivery{{
				TargetID: "bili:1", Platform: tasks.PlatformBilibili, Status: tasks.DeliveryDone,
				ExternalID: "BV1xx411c7mE", ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mE",
				RemoteState: "0", ReceiptVerifiedAt: now, SeasonID: "9000011", CollectionStatus: "MANUAL",
			}},
		},
	}
	policy := TargetConfigPolicy{
		ConfigLoaded:      true,
		DisabledPlatforms: map[tasks.Platform]bool{tasks.PlatformAcfun: true},
	}
	report := BuildDryRunReportWithPolicy(records, func(p string) SourceProbeState {
		if p == "/present/video.mp4" {
			return SourcePresent
		}
		return SourceMissing
	}, policy)
	if !report.DryRun {
		t.Fatal("expected DryRun=true")
	}
	if report.TotalRecords != len(records) {
		t.Fatalf("TotalRecords = %d, want %d", report.TotalRecords, len(records))
	}
	for _, cat := range []string{
		"download_failed",
		"candidate_bvid_unverified",
		"disabled_target_failed",
		"safe_retryable",
		"pending_collection",
		"manual_collection",
	} {
		if report.Counts["category:"+cat] != 1 {
			t.Fatalf("category %s count = %d, want 1 (counts=%#v)", cat, report.Counts["category:"+cat], report.Counts)
		}
	}
	if report.Counts["category:source_missing"] != 2 {
		t.Fatalf("source_missing count = %d, want 2 (full + partial)", report.Counts["category:source_missing"])
	}
}

func TestEvidenceSanitizesSecretsAndPaths(t *testing.T) {
	raw := "upload failed token=secret123 sessdata=abc /root/private/video.mp4"
	got := sanitizeEvidence(raw, 200)
	if strings.Contains(got, "secret123") || strings.Contains(got, "abc") || strings.Contains(got, "/root/private") {
		t.Fatalf("sensitive data leaked in evidence: %q", got)
	}
}

func TestProbeLocalSourceDistinguishesMissingAndUnchecked(t *testing.T) {
	if got := probeLocalSource(""); got != SourceUnchecked {
		t.Fatalf("empty path = %s, want unchecked", got)
	}
	if got := probeLocalSource(filepath.Join(t.TempDir(), "missing.mp4")); got != SourceMissing {
		t.Fatalf("missing path = %s, want missing", got)
	}
	f := filepath.Join(t.TempDir(), "ok.mp4")
	if err := os.WriteFile(f, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := probeLocalSource(f); got != SourcePresent {
		t.Fatalf("present path = %s, want present", got)
	}
}

func TestApplyForwardCleanupBackfillReportsCandidatesReadOnly(t *testing.T) {
	dir := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(dir, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(media, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := tasks.Record{
		ID: "fwd-1", Status: tasks.StatusDone, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		Task: tasks.Task{
			ID: "fwd-1", Kind: tasks.KindForward, SourceOwnership: tasks.SourceOwnedByTGBot,
			Status: tasks.StatusDone, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		},
		Deliveries: []tasks.Delivery{{
			TargetID: "tg", Required: true, Platform: tasks.PlatformTelegram,
			Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: now,
		}},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	// A second eligible forward still shares its file with a live replay. It
	// must be reported as temporarily unreclaimable instead of a candidate.
	sharedMedia := filepath.Join(dir, "shared.mp4")
	if err := os.WriteFile(sharedMedia, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedRecord := record
	sharedRecord.ID = "fwd-shared"
	sharedRecord.ArtifactPaths = []string{sharedMedia}
	sharedRecord.Task.ID = "fwd-shared"
	sharedRecord.Task.MediaPaths = []string{sharedMedia}
	if _, _, err := ledger.CreateOrGet(sharedRecord); err != nil {
		t.Fatal(err)
	}
	ref := tasks.Record{
		ID: "replay-ref", Status: tasks.StatusUploading,
		ArtifactPaths: []string{sharedMedia}, CreatedAt: now, UpdatedAt: now,
		Task: tasks.Task{ID: "replay-ref", Kind: tasks.KindForward, MediaPaths: []string{sharedMedia}, CreatedAt: now, UpdatedAt: now},
	}
	if _, _, err := ledger.CreateOrGet(ref); err != nil {
		t.Fatal(err)
	}

	report := BuildDryRunReportWithPolicy(ledger.Records(), nil, TargetConfigPolicy{})
	ApplyForwardCleanupBackfill(&report, ledger)
	if report.ForwardCleanupBackfillCandidates != 1 {
		t.Fatalf("candidates = %d, want 1", report.ForwardCleanupBackfillCandidates)
	}
	if report.ForwardCleanupBackfillBytes != 5 {
		t.Fatalf("bytes = %d, want 5", report.ForwardCleanupBackfillBytes)
	}
	if report.ForwardCleanupBackfillSharedCandidates != 1 {
		t.Fatalf("shared candidates = %d, want 1", report.ForwardCleanupBackfillSharedCandidates)
	}
	if report.ForwardCleanupBackfillSharedBytes != 6 {
		t.Fatalf("shared bytes = %d, want 6", report.ForwardCleanupBackfillSharedBytes)
	}

	// The dry-run must not back-fill a deadline on the historical record.
	got, found := ledger.Get("fwd-1")
	if !found {
		t.Fatal("record disappeared during dry-run")
	}
	if !got.CleanupAfter.IsZero() {
		t.Fatalf("dry-run persisted a deadline: %s", got.CleanupAfter)
	}
}

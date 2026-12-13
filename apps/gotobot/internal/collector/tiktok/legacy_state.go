package tiktok

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"

	"gotobot/internal/media"
)

const maxLegacyManifestBytes = 32 * 1024 * 1024

type LegacyStateManifest struct {
	SchemaVersion  int             `json:"schema_version"`
	GeneratedAt    time.Time       `json:"generated_at,omitempty"`
	SourceDBSHA256 string          `json:"source_db_sha256,omitempty"`
	IntegrityCheck string          `json:"integrity_check,omitempty"`
	Accounts       []LegacyAccount `json:"accounts"`
}

type LegacyAccount struct {
	AccountID       string                 `json:"account_id"`
	ProfileURL      string                 `json:"profile_url"`
	DisplayName     string                 `json:"display_name,omitempty"`
	StartDate       string                 `json:"start_date,omitempty"`
	LastVideoDate   string                 `json:"last_video_date,omitempty"`
	Enabled         *bool                  `json:"enabled,omitempty"`
	Bilibili        LegacyBilibili         `json:"bilibili,omitempty"`
	ConfigRows      []LegacyConfigRow      `json:"config_rows,omitempty"`
	ProcessedVideos []LegacyVideoRecord    `json:"processed_videos"`
	CollectionTasks []LegacyCollectionTask `json:"collection_tasks,omitempty"`
}

type LegacyBilibili struct {
	AccountID   string   `json:"account_id,omitempty"`
	TitlePrefix string   `json:"title_prefix,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	SeasonID    string   `json:"season_id,omitempty"`
}

type LegacyVideoRecord struct {
	RawAccountURL string `json:"raw_account_url,omitempty"`
	VideoID       string `json:"video_id"`
	Date          string `json:"date,omitempty"`
	Status        string `json:"status"`
	CreatedAt     string `json:"created_at,omitempty"`
	AID           string `json:"aid,omitempty"`
	BVID          string `json:"bvid,omitempty"`
}

type LegacyConfigRow struct {
	AccountID string `json:"account_id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
}

type LegacyCollectionTask struct {
	AccountID    string `json:"account_id"`
	VideoID      string `json:"video_id"`
	SeasonID     string `json:"season_id"`
	AID          string `json:"aid,omitempty"`
	BVID         string `json:"bvid,omitempty"`
	Status       string `json:"status"`
	Attempts     int    `json:"attempts"`
	NextRetryAt  int64  `json:"next_retry_at"`
	ErrorSummary string `json:"error_summary,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
}

type LegacyImportReport struct {
	AccountID           string
	ArchiveImported     int
	LedgerImported      int
	SeenImported        int
	Retryable           int
	CollectionTasksRead int
	WithBVIDOrAID       int
	WithoutBVIDAndAID   int
}

func ImportLegacyStateFile(path, accountID, targetURL string, stateStore *collectors.StateStore, archive *collectors.ArchiveStore, ledger *tasks.Ledger) (LegacyImportReport, error) {
	manifest, err := loadLegacyManifest(path)
	if err != nil {
		return LegacyImportReport{}, err
	}
	if manifest.SchemaVersion == 0 {
		return LegacyImportReport{}, nil
	}
	return ImportLegacyState(manifest, accountID, targetURL, stateStore, archive, ledger)
}

func ImportAllLegacyStateFile(path string, stateStore *collectors.StateStore, archive *collectors.ArchiveStore, ledger *tasks.Ledger) ([]LegacyImportReport, error) {
	manifest, err := loadLegacyManifest(path)
	if err != nil {
		return nil, err
	}
	reports := make([]LegacyImportReport, 0, len(manifest.Accounts))
	for _, acc := range manifest.Accounts {
		id := normalizeTikTokAccount(acc.AccountID)
		if id == "" {
			id = normalizeTikTokAccount(acc.ProfileURL)
		}
		report, err := ImportLegacyState(manifest, id, acc.ProfileURL, stateStore, archive, ledger)
		if err != nil {
			return nil, err
		}
		reports = append(reports, report)
	}
	return reports, nil
}

func loadLegacyManifest(path string) (LegacyStateManifest, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return LegacyStateManifest{}, nil
	}
	data, err := media.ReadBoundedFile(path, maxLegacyManifestBytes)
	if err != nil {
		return LegacyStateManifest{}, fmt.Errorf("read TikTok legacy state manifest: %w", err)
	}
	if len(data) == 0 || len(data) > maxLegacyManifestBytes {
		return LegacyStateManifest{}, errors.New("TikTok legacy state manifest size is invalid")
	}
	var manifest LegacyStateManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return LegacyStateManifest{}, errors.New("decode TikTok legacy state manifest")
	}
	if manifest.SchemaVersion != 1 && manifest.SchemaVersion != 2 {
		return LegacyStateManifest{}, fmt.Errorf("unsupported TikTok legacy state schema %d", manifest.SchemaVersion)
	}
	return manifest, nil
}

func ImportLegacyState(manifest LegacyStateManifest, accountID, targetURL string, stateStore *collectors.StateStore, archive *collectors.ArchiveStore, ledger *tasks.Ledger) (LegacyImportReport, error) {
	accountID = normalizeTikTokAccount(accountID)
	if accountID == "" {
		return LegacyImportReport{}, errors.New("TikTok legacy import account ID is required")
	}
	if stateStore == nil || archive == nil {
		return LegacyImportReport{}, errors.New("TikTok legacy import state/archive stores are required")
	}
	legacy, found, err := matchLegacyAccount(manifest.Accounts, accountID, targetURL)
	if err != nil {
		return LegacyImportReport{}, err
	}
	if !found {
		return LegacyImportReport{}, fmt.Errorf("TikTok legacy state has no account matching %q", accountID)
	}

	collectionByVideo := make(map[string][]LegacyCollectionTask, len(legacy.CollectionTasks))
	videoIDs := make(map[string]bool, len(legacy.ProcessedVideos))
	for _, item := range legacy.ProcessedVideos {
		id := strings.TrimSpace(item.VideoID)
		if id == "" || videoIDs[id] || normalizeLegacyStatus(item.Status) == "" {
			return LegacyImportReport{}, errors.New("invalid or duplicate legacy video identity; reconcile before import")
		}
		videoIDs[id] = true
	}
	collectionKeys := make(map[string]bool, len(legacy.CollectionTasks))
	for _, ct := range legacy.CollectionTasks {
		vid := strings.TrimSpace(ct.VideoID)
		key := ct.AccountID + "\x00" + vid + "\x00" + ct.SeasonID
		if !videoIDs[vid] || strings.TrimSpace(ct.SeasonID) == "" || collectionKeys[key] {
			return LegacyImportReport{}, errors.New("orphan or duplicate legacy collection task; reconcile before import")
		}
		collectionKeys[key] = true
		collectionByVideo[vid] = append(collectionByVideo[vid], ct)
	}

	lastVideoDate := strings.TrimSpace(legacy.LastVideoDate)
	if lastVideoDate == "" {
		for _, cfgRow := range legacy.ConfigRows {
			if strings.TrimSpace(cfgRow.Key) == "last_video_date" && strings.TrimSpace(cfgRow.Value) != "" {
				lastVideoDate = strings.TrimSpace(cfgRow.Value)
				break
			}
		}
	}

	seeds := make([]collectors.LegacyArchiveSeed, 0, len(legacy.ProcessedVideos))
	seenIDs := make([]string, 0, len(legacy.ProcessedVideos))
	ledgerRecords := make([]tasks.Record, 0, len(legacy.ProcessedVideos))
	retryable := 0
	withIDs := 0
	withoutIDs := 0

	for _, item := range legacy.ProcessedVideos {
		videoID := strings.TrimSpace(item.VideoID)
		rawStatus := strings.TrimSpace(item.Status)
		status := normalizeLegacyStatus(rawStatus)
		if videoID == "" || status == "" {
			continue
		}

		aid := strings.TrimSpace(item.AID)
		bvid := strings.TrimSpace(item.BVID)
		if aid != "" || bvid != "" {
			withIDs++
		} else {
			withoutIDs++
		}

		ctList := collectionByVideo[videoID]
		archiveStatus, freezeSeen, biliState, seriesState := classifyLegacyRecord(status, ctList)
		if archiveStatus == collectors.ArchiveLegacyRetryable {
			retryable++
		}
		if freezeSeen {
			seenIDs = append(seenIDs, videoID)
		}

		published := parseLegacyDate(item.Date)
		created := parseLegacyCreatedAt(item.CreatedAt, published)
		rawAccURL := strings.TrimSpace(item.RawAccountURL)
		if rawAccURL == "" {
			rawAccURL = legacy.ProfileURL
		}

		metadata := map[string]string{
			"legacy_source":          "tiktok_sqlite",
			"legacy_schema_version":  strconv.Itoa(manifest.SchemaVersion),
			"legacy_status":          status,
			"legacy_raw_status":      rawStatus,
			"legacy_raw_account_url": rawAccURL,
			"legacy_account_url":     legacy.ProfileURL,
			"legacy_video_id":        videoID,
			"legacy_date":            strings.TrimSpace(item.Date),
			"legacy_created_at":      strings.TrimSpace(item.CreatedAt),
			"legacy_last_video_date": lastVideoDate,
			"legacy_display_state":   deriveLegacyDisplayState(status, biliState, seriesState),
		}
		if legacy.StartDate != "" {
			metadata["legacy_start_date"] = strings.TrimSpace(legacy.StartDate)
		}
		if aid != "" {
			metadata["legacy_aid"] = aid
		}
		if bvid != "" {
			metadata["legacy_bvid"] = bvid
		}
		if biliState != "" {
			metadata["legacy_bilibili_state"] = biliState
		}
		if seriesState != "" {
			metadata["legacy_bilibili_series_state"] = seriesState
		}
		if legacy.Bilibili.AccountID != "" {
			metadata["legacy_bilibili_account_id"] = legacy.Bilibili.AccountID
		}
		if legacy.Bilibili.SeasonID != "" {
			metadata["legacy_bilibili_season_id"] = legacy.Bilibili.SeasonID
		}
		if legacy.Bilibili.TitlePrefix != "" {
			metadata["legacy_bilibili_title_prefix"] = legacy.Bilibili.TitlePrefix
		}
		if len(legacy.Bilibili.Tags) > 0 {
			metadata["legacy_bilibili_tags"] = strings.Join(legacy.Bilibili.Tags, ",")
		}
		if len(legacy.ConfigRows) > 0 {
			if rawCfg, encErr := json.Marshal(legacy.ConfigRows); encErr == nil {
				metadata["legacy_config_rows"] = string(rawCfg)
			}
		}
		if len(ctList) > 0 {
			if rawCT, encErr := json.Marshal(ctList); encErr == nil {
				metadata["legacy_collection_tasks"] = string(rawCT)
			}
			// Preserve primary collection task fields directly for easy inspection.
			metadata["legacy_collection_status"] = strings.TrimSpace(ctList[0].Status)
			metadata["legacy_collection_season_id"] = strings.TrimSpace(ctList[0].SeasonID)
		}

		post := collectors.CollectedPost{
			Source:       collectors.SourceIdentity{Platform: "tiktok", Account: accountID, ContentID: videoID},
			Kind:         "tiktok_legacy_video",
			Author:       strings.TrimSpace(legacy.DisplayName),
			URL:          canonicalTikTokVideoURL(accountID, videoID),
			PublishedAt:  published,
			Metadata:     metadata,
			DiscoveredAt: created,
		}
		seeds = append(seeds, collectors.LegacyArchiveSeed{Post: post, Status: archiveStatus, ErrorCode: legacyErrorCode(status)})
		if ledger != nil && biliState != "" {
			ledgerRecords = append(ledgerRecords, legacyBilibiliRecord(post, legacy.Bilibili.AccountID, status, biliState, seriesState, aid, bvid, created))
		}
	}

	// Check collisions before touching any durable store. Existing live records
	// are authoritative; never silently treat an unrelated record as imported.
	for _, seed := range seeds {
		existing, found, err := archive.Get(seed.Post.ExternalKey())
		if err != nil {
			return LegacyImportReport{}, err
		}
		if found {
			if err := verifyArchiveProjection(existing, seed.Post.Metadata); err != nil {
				return LegacyImportReport{}, err
			}
		}
	}
	if ledger != nil {
		existingByKey := make(map[string]tasks.Record)
		duplicateKeys := make(map[string]bool)
		for _, existing := range ledger.Records() {
			key := existing.Task.ExternalKey
			if _, ok := existingByKey[key]; ok {
				duplicateKeys[key] = true
			}
			existingByKey[key] = existing
		}
		for _, expected := range ledgerRecords {
			key := expected.Task.ExternalKey
			if duplicateKeys[key] {
				return LegacyImportReport{}, errors.New("multiple ledger records require reconciliation before legacy import")
			}
			if existing, ok := existingByKey[key]; ok {
				if err := verifyLedgerProjection(existing, expected); err != nil {
					return LegacyImportReport{}, err
				}
			}
		}
	}
	imported, err := archive.ImportLegacySeeds(seeds)
	if err != nil {
		return LegacyImportReport{}, err
	}
	for _, seed := range seeds {
		existing, found, err := archive.Get(seed.Post.ExternalKey())
		if err != nil || !found {
			return LegacyImportReport{}, errors.New("legacy archive projection missing after import")
		}
		if err := verifyArchiveProjection(existing, seed.Post.Metadata); err != nil {
			return LegacyImportReport{}, err
		}
	}
	state, _, err := stateStore.Load("tiktok:" + accountID)
	if err != nil {
		return LegacyImportReport{}, err
	}
	cursor, err := mergeTikTokLegacyCursor(state.Cursor, seenIDs, lastVideoDate)
	if err != nil {
		return LegacyImportReport{}, err
	}
	state.SourceKey = "tiktok:" + accountID
	state.Cursor = cursor
	// The imported SQLite state is an explicit baseline. Setting this true is
	// important: the first Go scan must deliver posts newer than the legacy run,
	// not silently baseline them away.
	state.BaselineReady = true
	ledgerImported := 0
	if ledger != nil {
		for _, record := range ledgerRecords {
			actual, existed, err := ledger.CreateOrGet(record)
			if err != nil {
				return LegacyImportReport{}, fmt.Errorf("import TikTok legacy ledger record: %w", err)
			}
			if err := verifyLedgerProjection(actual, record); err != nil {
				return LegacyImportReport{}, err
			}
			if !existed {
				ledgerImported++
			}
		}
	}
	// Publish the baseline only after the archive and ledger are both durable
	// and validated. A failed import can be rerun; never start scanning from an
	// incompletely imported baseline.
	if err := stateStore.Save(state); err != nil {
		return LegacyImportReport{}, err
	}
	return LegacyImportReport{
		AccountID:           accountID,
		ArchiveImported:     imported,
		LedgerImported:      ledgerImported,
		SeenImported:        len(seenIDs),
		Retryable:           retryable,
		CollectionTasksRead: len(legacy.CollectionTasks),
		WithBVIDOrAID:       withIDs,
		WithoutBVIDAndAID:   withoutIDs,
	}, nil
}

func verifyArchiveProjection(actual collectors.ArchiveRecord, expected map[string]string) error {
	for key, value := range expected {
		if actual.Metadata[key] != strings.TrimSpace(value) {
			return fmt.Errorf("legacy archive field %s mismatch on %s", key, actual.ExternalKey)
		}
	}
	return nil
}

func verifyLedgerProjection(actual, expected tasks.Record) error {
	if actual.ID != expected.ID || actual.Task.ProducerID != "legacy-tiktok-sqlite" ||
		actual.Task.ExternalKey != expected.Task.ExternalKey || len(actual.Deliveries) != 1 || len(expected.Deliveries) != 1 {
		return errors.New("legacy ledger identity conflict; reconcile before import")
	}
	a, e := actual.Deliveries[0], expected.Deliveries[0]
	if a.TargetID != e.TargetID || a.AccountID != e.AccountID || a.Platform != e.Platform ||
		a.ExternalID != e.ExternalID || a.ExternalURL != e.ExternalURL || !a.Required ||
		actual.Status == tasks.StatusPending || actual.Status == tasks.StatusRunning {
		return errors.New("legacy ledger receipt conflict; reconcile before import")
	}
	return nil
}

// VerifyLegacyImport checks that every processed row and its associated
// collection tasks and config rows in the manifest are losslessly present in
// the ArchiveStore, StateStore, and Ledger.
func VerifyLegacyImport(manifest LegacyStateManifest, accountID string, stateStore *collectors.StateStore, archive *collectors.ArchiveStore, ledger *tasks.Ledger) error {
	accountID = normalizeTikTokAccount(accountID)
	legacy, found, err := matchLegacyAccount(manifest.Accounts, accountID, "")
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("account %q not in manifest", accountID)
	}
	state, ok, err := stateStore.Load("tiktok:" + accountID)
	if err != nil || !ok || !state.BaselineReady {
		return fmt.Errorf("state for tiktok:%s missing or baseline not ready", accountID)
	}
	cur, err := decodeTikTokCursor(state.Cursor)
	if err != nil {
		return err
	}
	lastVideoDate := strings.TrimSpace(legacy.LastVideoDate)
	if lastVideoDate == "" {
		for _, row := range legacy.ConfigRows {
			if strings.TrimSpace(row.Key) == "last_video_date" {
				lastVideoDate = strings.TrimSpace(row.Value)
				break
			}
		}
	}
	if cur.LegacyLastVideoDate < lastVideoDate {
		return errors.New("legacy date cursor missing or regressed")
	}
	seenSet := make(map[string]struct{}, len(cur.SeenIDs))
	for _, id := range cur.SeenIDs {
		seenSet[id] = struct{}{}
	}
	collectionByVideo := make(map[string][]LegacyCollectionTask, len(legacy.CollectionTasks))
	for _, ct := range legacy.CollectionTasks {
		collectionByVideo[strings.TrimSpace(ct.VideoID)] = append(collectionByVideo[strings.TrimSpace(ct.VideoID)], ct)
	}

	ledgerByKey := make(map[string]tasks.Record)
	if ledger != nil {
		for _, rec := range ledger.Records() {
			ledgerByKey[rec.Task.ExternalKey] = rec
		}
	}

	for _, item := range legacy.ProcessedVideos {
		vid := strings.TrimSpace(item.VideoID)
		status := normalizeLegacyStatus(item.Status)
		if vid == "" || status == "" {
			continue
		}
		key := "tiktok:" + accountID + ":" + vid
		rec, ok, err := archive.Get(key)
		if err != nil || !ok {
			return fmt.Errorf("archive missing %s", key)
		}
		rawAccountURL := strings.TrimSpace(item.RawAccountURL)
		if rawAccountURL == "" {
			rawAccountURL = legacy.ProfileURL
		}
		expectedFields := map[string]string{
			"legacy_video_id": vid, "legacy_status": status, "legacy_raw_status": item.Status,
			"legacy_date": item.Date, "legacy_created_at": item.CreatedAt,
			"legacy_raw_account_url": rawAccountURL, "legacy_account_url": legacy.ProfileURL,
			"legacy_last_video_date": lastVideoDate, "legacy_start_date": legacy.StartDate,
			"legacy_aid": item.AID, "legacy_bvid": item.BVID,
			"legacy_bilibili_account_id":   legacy.Bilibili.AccountID,
			"legacy_bilibili_season_id":    legacy.Bilibili.SeasonID,
			"legacy_bilibili_title_prefix": legacy.Bilibili.TitlePrefix,
			"legacy_bilibili_tags":         strings.Join(legacy.Bilibili.Tags, ","),
		}
		if err := verifyArchiveProjection(rec, expectedFields); err != nil {
			return err
		}
		if len(legacy.ConfigRows) > 0 {
			var got []LegacyConfigRow
			if err := json.Unmarshal([]byte(rec.Metadata["legacy_config_rows"]), &got); err != nil || !reflect.DeepEqual(got, legacy.ConfigRows) {
				return fmt.Errorf("archive config rows mismatch on %s", key)
			}
		}
		if rec.Metadata["legacy_video_id"] != vid {
			return fmt.Errorf("archive field mismatch on %s", key)
		}
		if strings.TrimSpace(item.AID) != "" && rec.Metadata["legacy_aid"] != strings.TrimSpace(item.AID) {
			return fmt.Errorf("archive aid mismatch on %s", key)
		}
		if strings.TrimSpace(item.BVID) != "" && rec.Metadata["legacy_bvid"] != strings.TrimSpace(item.BVID) {
			return fmt.Errorf("archive bvid mismatch on %s", key)
		}
		if cts := collectionByVideo[vid]; len(cts) > 0 {
			var got []LegacyCollectionTask
			if err := json.Unmarshal([]byte(rec.Metadata["legacy_collection_tasks"]), &got); err != nil || !reflect.DeepEqual(got, cts) {
				return fmt.Errorf("archive collection task fields mismatch on %s", key)
			}
		}
		_, freezeSeen, biliState, seriesState := classifyLegacyRecord(status, collectionByVideo[vid])
		if rec.Metadata["legacy_display_state"] != deriveLegacyDisplayState(status, biliState, seriesState) {
			return fmt.Errorf("legacy display state mismatch on %s", key)
		}
		if freezeSeen {
			if _, ok := seenSet[vid]; !ok {
				return fmt.Errorf("cursor seen_ids missing %s", vid)
			}
		}
		if ledger != nil && biliState != "" {
			lrec, ok := ledgerByKey[key]
			if !ok {
				return fmt.Errorf("ledger missing %s", key)
			}
			expected := legacyBilibiliRecord(collectors.CollectedPost{
				Source: collectors.SourceIdentity{Platform: "tiktok", Account: accountID, ContentID: vid},
			}, legacy.Bilibili.AccountID, status, biliState, seriesState, item.AID, item.BVID, time.Time{})
			if err := verifyLedgerProjection(lrec, expected); err != nil {
				return err
			}
		}
	}
	return nil
}

func mergeTikTokLegacyCursor(raw string, seenIDs []string, lastVideoDate string) (string, error) {
	cur, err := decodeTikTokCursor(raw)
	if err != nil {
		return "", err
	}
	seen := make(map[string]struct{}, len(cur.SeenIDs)+len(seenIDs))
	merged := make([]string, 0, len(cur.SeenIDs)+len(seenIDs))
	for _, id := range append(append([]string(nil), cur.SeenIDs...), seenIDs...) {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		merged = append(merged, id)
	}
	cur.SeenIDs = merged
	lastVideoDate = strings.TrimSpace(lastVideoDate)
	if lastVideoDate != "" && lastVideoDate > cur.LegacyLastVideoDate {
		cur.LegacyLastVideoDate = lastVideoDate
	}
	encoded, err := json.Marshal(cur)
	if err != nil {
		return "", errors.New("encode TikTok legacy cursor")
	}
	return string(encoded), nil
}

func matchLegacyAccount(accounts []LegacyAccount, accountID, targetURL string) (LegacyAccount, bool, error) {
	targetAccount := normalizeTikTokAccount(targetURL)
	var matched *LegacyAccount
	for index := range accounts {
		candidate := accounts[index]
		candidateID := normalizeTikTokAccount(candidate.AccountID)
		if candidateID == "" {
			candidateID = normalizeTikTokAccount(candidate.ProfileURL)
		}
		if candidateID != accountID && (targetAccount == "" || candidateID != targetAccount) {
			continue
		}
		if matched != nil {
			return LegacyAccount{}, false, errors.New("TikTok legacy state contains duplicate matching accounts")
		}
		copy := candidate
		copy.AccountID = candidateID
		copy.ProfileURL = strings.TrimSpace(copy.ProfileURL)
		matched = &copy
	}
	if matched == nil {
		return LegacyAccount{}, false, nil
	}
	return *matched, true, nil
}

func normalizeTikTokAccount(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if idx := strings.Index(strings.ToLower(value), "tiktok.com/@"); idx >= 0 {
		value = value[idx+len("tiktok.com/@"):]
		if cut := strings.IndexAny(value, "/?#"); cut >= 0 {
			value = value[:cut]
		}
	}
	value = strings.TrimSpace(strings.TrimPrefix(value, "@"))
	return strings.ToLower(value)
}

func normalizeLegacyStatus(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) > 80 {
		value = value[:80]
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			continue
		}
		return "unknown"
	}
	return value
}

func classifyLegacyRecord(status string, cts []LegacyCollectionTask) (archiveStatus collectors.ArchiveStatus, freezeSeen bool, biliState, seriesState string) {
	switch {
	case status == "downloaded":
		// Downloaded only: not uploaded, keep out of Bilibili ledger, freeze
		// duplicate discovery unless explicitly re-queued.
		return collectors.ArchiveLegacySeen, true, "", ""
	case status == "pending_verification":
		// Ambiguous legacy result: freeze automatic retransmission, do not
		// manufacture success.
		return collectors.ArchiveLegacySeen, true, "pending_verification", ""
	case strings.HasPrefix(status, "ok"):
		biliState = "uploaded"
		archiveStatus = collectors.ArchiveLegacyCompleted
		freezeSeen = true
	case strings.HasPrefix(status, "exists"):
		biliState = "exists"
		archiveStatus = collectors.ArchiveLegacyCompleted
		freezeSeen = true
	case strings.HasPrefix(status, "fail"):
		biliState = "failed"
		archiveStatus = collectors.ArchiveLegacyRetryable
		freezeSeen = false
	default:
		return collectors.ArchiveLegacyRetryable, false, "", ""
	}

	// Combine collection_tasks table status with processed.status so that
	// ok_pending_collection / ok_series_failed with ADDED tasks reflect ADDED.
	for _, ct := range cts {
		s := strings.ToUpper(strings.TrimSpace(ct.Status))
		if s == "ADDED" || s == "EXISTS" {
			seriesState = "added"
			break
		}
		if s == "MANUAL" {
			seriesState = "manual"
		} else if s == "PENDING" && seriesState == "" {
			seriesState = "pending"
		}
	}
	if seriesState == "" {
		if strings.HasSuffix(status, "_series_added") {
			seriesState = "added"
		} else if strings.HasSuffix(status, "_series_failed") {
			seriesState = "failed"
		} else if strings.HasSuffix(status, "_pending_collection") {
			seriesState = "pending"
		}
	}
	return archiveStatus, freezeSeen, biliState, seriesState
}

func deriveLegacyDisplayState(status, biliState, seriesState string) string {
	if status == "downloaded" {
		return "downloaded_only"
	}
	if biliState == "pending_verification" {
		return "pending_verification_frozen"
	}
	if biliState == "failed" {
		return "upload_failed"
	}
	if biliState == "uploaded" || biliState == "exists" {
		if seriesState == "added" {
			return biliState + "_collection_added"
		}
		if seriesState == "failed" || seriesState == "manual" {
			return biliState + "_collection_" + seriesState
		}
		if seriesState == "pending" {
			return biliState + "_collection_pending"
		}
		return biliState
	}
	return status
}

func legacyErrorCode(status string) string {
	archiveStatus, _, _, _ := classifyLegacyRecord(status, nil)
	if archiveStatus != collectors.ArchiveLegacyRetryable {
		return ""
	}
	return "legacy_" + status
}

func legacyBilibiliRecord(post collectors.CollectedPost, biliAccountID, legacyStatus, biliState, seriesState, aid, bvid string, at time.Time) tasks.Record {
	status := tasks.StatusDone
	// The SQLite status is an old sender's classification, not a persisted
	// per-target Bilibili receipt. Preserve that history without manufacturing
	// Attempts or a current-round verified delivery receipt.
	deliveryStatus := tasks.DeliveryUncertain
	if biliState == "failed" {
		status = tasks.StatusFailed
		deliveryStatus = tasks.DeliveryFailed
	}
	warning := ""
	if seriesState == "failed" || seriesState == "manual" {
		warning = "legacy_bilibili_series_" + seriesState
	} else if biliState == "pending_verification" {
		warning = "legacy_pending_verification"
	}

	accID := strings.TrimSpace(biliAccountID)
	targetID := "bilibili:legacy"
	if accID != "" {
		targetID = "bilibili:" + accID
	} else {
		accID = "legacy"
	}
	extID := strings.TrimSpace(bvid)
	extURL := ""
	if extID != "" {
		extURL = "https://www.bilibili.com/video/" + extID
	} else if strings.TrimSpace(aid) != "" {
		extID = "av" + strings.TrimSpace(aid)
	}

	task := tasks.Task{
		ID:              legacyTaskID(post.ExternalKey()),
		Kind:            tasks.KindForward,
		Source:          tasks.RouteSource{Site: "tiktok", Account: post.Source.Account, ContentID: post.Source.ContentID},
		ProducerID:      "legacy-tiktok-sqlite",
		ExternalKey:     post.ExternalKey(),
		PayloadClass:    tasks.PayloadMedia,
		Status:          status,
		Warning:         warning,
		SourceOwnership: tasks.SourceOwnedExternal,
		CreatedAt:       at,
		UpdatedAt:       at,
		Deliveries: []tasks.Delivery{{
			TargetID:    targetID,
			DisplayName: "Legacy TikTok→Bilibili",
			Platform:    tasks.PlatformBilibili,
			AccountID:   accID,
			Required:    true,
			Status:      deliveryStatus,
			ExternalID:  extID,
			ExternalURL: extURL,
			Error:       legacyDeliveryError(biliState),
			UpdatedAt:   at,
		}},
	}
	return tasks.RecordForTask(task, "legacy-tiktok-sqlite", false)
}

func legacyDeliveryError(state string) string {
	switch state {
	case "failed":
		return "legacy_upload_failed"
	case "pending_verification":
		return "legacy_pending_verification"
	default:
		return "legacy_delivery_receipt_unverified"
	}
}

func legacyTaskID(externalKey string) string {
	sum := sha256.Sum256([]byte("legacy-tiktok-sqlite\x00" + externalKey))
	return "legacy-tiktok-" + hex.EncodeToString(sum[:12])
}

func parseLegacyDate(value string) time.Time {
	value = strings.TrimSpace(value)
	if len(value) != 8 {
		return time.Time{}
	}
	parsed, err := time.Parse("20060102", value)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func parseLegacyCreatedAt(value string, fallback time.Time) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, time.RFC3339Nano} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	if !fallback.IsZero() {
		return fallback.UTC()
	}
	return time.Now().UTC()
}

func canonicalTikTokVideoURL(accountID, videoID string) string {
	return "https://www.tiktok.com/@" + accountID + "/video/" + strings.TrimSpace(videoID)
}

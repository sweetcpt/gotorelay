package collectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	storepkg "gotobot/internal/store"
	"gotobot/internal/store/state"
)

type ArchiveStatus string

const (
	ArchiveDiscovered   ArchiveStatus = "discovered"
	ArchiveBaseline     ArchiveStatus = "baseline"
	ArchiveTaskPending  ArchiveStatus = "task_pending"
	ArchiveTaskCreated  ArchiveStatus = "task_created"
	ArchiveTaskFailed   ArchiveStatus = "task_failed"
	ArchiveUnrouted     ArchiveStatus = "unrouted"
	ArchiveReplayCached ArchiveStatus = "replay_cached"
	// ArchiveLegacySeen means an old sender recorded that a submission was
	// accepted, NOT that every required delivery target completed. Keep the
	// content permanently deduplicated without fabricating a task or receipt.
	ArchiveLegacySeen      ArchiveStatus = "legacy_seen"
	ArchiveLegacyCompleted ArchiveStatus = "legacy_completed"
	ArchiveLegacyRetryable ArchiveStatus = "legacy_retryable"
)

type ArchivedMedia struct {
	ID                string `json:"id,omitempty"`
	Type              string `json:"type,omitempty"`
	AltText           string `json:"alt_text,omitempty"`
	TranslatedAltText string `json:"translated_alt_text,omitempty"`
	Fingerprint       string `json:"fingerprint,omitempty"`
	Size              int64  `json:"size,omitempty"`
	LocalPath         string `json:"local_path,omitempty"`
}

// ArchiveRecord is the internal durable source record. LocalPath is always
// relative to the configured media root; source media URLs are intentionally
// never persisted because they may be signed or credential-bearing.
type ArchiveRecord struct {
	ID             string            `json:"id"`
	ExternalKey    string            `json:"external_key"`
	Source         SourceIdentity    `json:"source"`
	Kind           string            `json:"kind,omitempty"`
	Author         string            `json:"author,omitempty"`
	Text           string            `json:"text,omitempty"`
	TranslatedText string            `json:"translated_text,omitempty"`
	URL            string            `json:"url,omitempty"`
	PublishedAt    time.Time         `json:"published_at,omitempty"`
	Media          []ArchivedMedia   `json:"media,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Status         ArchiveStatus     `json:"status"`
	TaskID         string            `json:"task_id,omitempty"`
	ErrorCode      string            `json:"error_code,omitempty"`
	LiveNotified   bool              `json:"live_notified,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

type ArchivePublicMedia struct {
	ID                string `json:"id,omitempty"`
	Type              string `json:"type,omitempty"`
	AltText           string `json:"alt_text,omitempty"`
	TranslatedAltText string `json:"translated_alt_text,omitempty"`
	Fingerprint       string `json:"fingerprint,omitempty"`
	Size              int64  `json:"size,omitempty"`
}

type ArchivePublicRecord struct {
	ID             string               `json:"id"`
	ExternalKey    string               `json:"external_key"`
	Source         SourceIdentity       `json:"source"`
	Kind           string               `json:"kind,omitempty"`
	Author         string               `json:"author,omitempty"`
	Text           string               `json:"text,omitempty"`
	TranslatedText string               `json:"translated_text,omitempty"`
	URL            string               `json:"url,omitempty"`
	PublishedAt    time.Time            `json:"published_at,omitempty"`
	Media          []ArchivePublicMedia `json:"media,omitempty"`
	Metadata       map[string]string    `json:"metadata,omitempty"`
	Status         ArchiveStatus        `json:"status"`
	TaskID         string               `json:"task_id,omitempty"`
	ErrorCode      string               `json:"error_code,omitempty"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

type ArchiveConfig struct {
	Path      string
	MediaRoot string
}

type ArchiveStore struct {
	path      string
	mediaRoot string
	mu        sync.RWMutex
	records   map[string]ArchiveRecord
	sqlite    *storepkg.Store
}

func NewArchiveStore(cfg ArchiveConfig) (*ArchiveStore, error) {
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		return nil, errors.New("archive path is required")
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("archive path must be absolute")
	}
	mediaRoot := strings.TrimSpace(cfg.MediaRoot)
	if mediaRoot != "" {
		if !filepath.IsAbs(mediaRoot) {
			return nil, errors.New("archive media root must be absolute")
		}
		mediaRoot = filepath.Clean(mediaRoot)
	}
	store := &ArchiveStore{path: filepath.Clean(path), mediaRoot: mediaRoot, records: map[string]ArchiveRecord{}}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func NewSQLiteArchiveStore(db *storepkg.Store, mediaRoot string) (*ArchiveStore, error) {
	if db == nil {
		return nil, errors.New("archive sqlite store is required")
	}
	if strings.TrimSpace(mediaRoot) != "" && !filepath.IsAbs(mediaRoot) {
		return nil, errors.New("archive media root must be absolute")
	}
	return &ArchiveStore{mediaRoot: filepath.Clean(mediaRoot), sqlite: db}, nil
}

// LegacyArchiveSeed imports historical source state without inventing a live
// GotoBot task. LegacySeen records only old-sender acceptance and suppresses
// automatic re-delivery pending explicit reconciliation. LegacyCompleted is
// retained for previously supported imports with their own evidence;
// retryable seeds remain eligible.
type LegacyArchiveSeed struct {
	Post      CollectedPost
	Status    ArchiveStatus
	ErrorCode string
}

// ImportLegacySeeds validates the entire batch before one atomic archive write.
// Existing records always win, so re-running a migration cannot downgrade or
// rewrite live state. Invalid/contradictory batches never partially alter
// either the in-memory archive or its persisted representation.
func (s *ArchiveStore) ImportLegacySeeds(seeds []LegacyArchiveSeed) (int, error) {
	if s == nil {
		return 0, errors.New("archive store is not configured")
	}
	if len(seeds) == 0 {
		return 0, nil
	}
	now := time.Now().UTC()
	if s.sqlite != nil {
		return s.importLegacySQLite(seeds, now)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := make(map[string]ArchiveRecord, len(seeds))
	for _, seed := range seeds {
		post := seed.Post
		post.Source = post.Source.Normalized()
		key := post.ExternalKey()
		if key == "" {
			return 0, errors.New("legacy archive seed has no stable external key")
		}
		status := seed.Status
		if status != ArchiveLegacySeen && status != ArchiveLegacyCompleted && status != ArchiveLegacyRetryable {
			return 0, errors.New("unsupported legacy archive status")
		}
		if status == ArchiveLegacySeen && strings.TrimSpace(seed.ErrorCode) != "" {
			return 0, errors.New("legacy seen seed cannot claim a delivery error or receipt")
		}
		if existing, duplicate := pending[key]; duplicate {
			if existing.Status != status {
				return 0, errors.New("contradictory legacy archive seed statuses")
			}
			continue
		}
		if _, exists := s.records[key]; exists {
			continue
		}
		if post.DiscoveredAt.IsZero() {
			post.DiscoveredAt = now
		}
		record := archiveRecordFromPost(post, key, s.mediaRoot, nil, now)
		record.ID = archiveRecordID(key)
		record.Status = status
		if strings.TrimSpace(seed.ErrorCode) != "" {
			record.ErrorCode = safeArchiveCode(seed.ErrorCode)
		}
		record.CreatedAt = post.DiscoveredAt.UTC()
		record.UpdatedAt = now
		pending[key] = record
	}
	if len(pending) == 0 {
		return 0, nil
	}
	previous := s.records
	updated := make(map[string]ArchiveRecord, len(previous)+len(pending))
	for key, record := range previous {
		updated[key] = record
	}
	for key, record := range pending {
		updated[key] = record
	}
	s.records = updated
	if err := s.saveLocked(); err != nil {
		s.records = previous
		return 0, err
	}
	return len(pending), nil
}

func (s *ArchiveStore) importLegacySQLite(seeds []LegacyArchiveSeed, now time.Time) (int, error) {
	rows := make([]storepkg.CollectorArchiveRow, 0, len(seeds))
	seen := make(map[string]ArchiveStatus)
	for _, seed := range seeds {
		post := seed.Post
		post.Source = post.Source.Normalized()
		key := post.ExternalKey()
		if key == "" {
			return 0, errors.New("legacy archive seed has no stable external key")
		}
		if seed.Status != ArchiveLegacySeen && seed.Status != ArchiveLegacyCompleted && seed.Status != ArchiveLegacyRetryable {
			return 0, errors.New("unsupported legacy archive status")
		}
		if seed.Status == ArchiveLegacySeen && strings.TrimSpace(seed.ErrorCode) != "" {
			return 0, errors.New("legacy seen seed cannot claim a delivery error or receipt")
		}
		if existing, ok := seen[key]; ok {
			if existing != seed.Status {
				return 0, errors.New("contradictory legacy archive seed statuses")
			}
			continue
		}
		seen[key] = seed.Status
		if post.DiscoveredAt.IsZero() {
			post.DiscoveredAt = now
		}
		record := archiveRecordFromPost(post, key, s.mediaRoot, nil, now)
		record.ID, record.Status, record.CreatedAt, record.UpdatedAt = archiveRecordID(key), seed.Status, post.DiscoveredAt.UTC(), now
		if seed.ErrorCode != "" {
			record.ErrorCode = safeArchiveCode(seed.ErrorCode)
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return 0, err
		}
		rows = append(rows, storepkg.CollectorArchiveRow{ArchiveKey: key, SourceKey: post.Source.Platform + ":" + post.Source.Account, ContentID: post.Source.ContentID, Status: string(record.Status), RecordJSON: string(raw)})
	}
	return s.sqlite.PutCollectorArchiveBatchIfAbsent(context.Background(), rows)
}

func (s *ArchiveStore) SaveDiscovered(post CollectedPost, localPaths []string) (ArchiveRecord, error) {
	if s == nil {
		return ArchiveRecord{}, errors.New("archive store is not configured")
	}
	post.Source = post.Source.Normalized()
	key := post.ExternalKey()
	if key == "" {
		return ArchiveRecord{}, errors.New("archive post has no stable external key")
	}
	now := time.Now().UTC()
	if post.DiscoveredAt.IsZero() {
		post.DiscoveredAt = now
	}
	record := archiveRecordFromPost(post, key, s.mediaRoot, localPaths, now)
	var previous ArchiveRecord
	var exists bool
	if s.sqlite != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		var err error
		previous, exists, err = s.Get(key)
		if err != nil {
			return ArchiveRecord{}, err
		}
	} else {
		s.mu.Lock()
		defer s.mu.Unlock()
		previous, exists = s.records[key]
	}
	if previous.ExternalKey != "" && exists {
		record.ID = previous.ID
		record.CreatedAt = previous.CreatedAt
		record.Status = previous.Status
		record.TaskID = previous.TaskID
		record.ErrorCode = previous.ErrorCode
		record.LiveNotified = previous.LiveNotified
		record.Media = mergeArchivedMedia(previous.Media, record.Media)
		if record.Text == "" {
			record.Text = previous.Text
		}
		if record.TranslatedText == "" {
			record.TranslatedText = previous.TranslatedText
		}
		if record.URL == "" {
			record.URL = previous.URL
		}
		if record.Author == "" {
			record.Author = previous.Author
		}
		if record.Kind == "" {
			record.Kind = previous.Kind
		}
		if len(record.Metadata) == 0 {
			record.Metadata = cloneStringMap(previous.Metadata)
		}
	} else {
		record.ID = archiveRecordID(key)
		record.CreatedAt = post.DiscoveredAt.UTC()
	}
	record.UpdatedAt = now
	if err := s.putRecord(record); err != nil {
		return ArchiveRecord{}, err
	}
	return cloneArchiveRecord(record), nil
}

func (s *ArchiveStore) Get(externalKey string) (ArchiveRecord, bool, error) {
	if s == nil {
		return ArchiveRecord{}, false, errors.New("archive store is not configured")
	}
	if s.sqlite != nil {
		row, found, err := s.sqlite.GetCollectorArchive(context.Background(), strings.TrimSpace(externalKey))
		if err != nil || !found {
			return ArchiveRecord{}, found, err
		}
		var record ArchiveRecord
		if err := json.Unmarshal([]byte(row.RecordJSON), &record); err != nil {
			return ArchiveRecord{}, false, err
		}
		return cloneArchiveRecord(record), true, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.records[strings.TrimSpace(externalKey)]
	return cloneArchiveRecord(record), ok, nil
}

func (s *ArchiveStore) ListPublic() ([]ArchivePublicRecord, error) {
	if s == nil {
		return nil, errors.New("archive store is not configured")
	}
	if s.sqlite != nil {
		rows, err := s.sqlite.ListCollectorArchive(context.Background())
		if err != nil {
			return nil, err
		}
		result := make([]ArchivePublicRecord, 0, len(rows))
		for _, row := range rows {
			var record ArchiveRecord
			if err := json.Unmarshal([]byte(row.RecordJSON), &record); err != nil {
				return nil, err
			}
			result = append(result, s.Public(record))
		}
		return result, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.records))
	for key := range s.records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]ArchivePublicRecord, 0, len(keys))
	for _, key := range keys {
		result = append(result, s.Public(s.records[key]))
	}
	return result, nil
}

func (s *ArchiveStore) Public(record ArchiveRecord) ArchivePublicRecord {
	media := make([]ArchivePublicMedia, 0, len(record.Media))
	for _, item := range record.Media {
		media = append(media, ArchivePublicMedia{ID: item.ID, Type: item.Type, AltText: item.AltText, TranslatedAltText: item.TranslatedAltText, Fingerprint: item.Fingerprint, Size: item.Size})
	}
	return ArchivePublicRecord{
		ID: record.ID, ExternalKey: record.ExternalKey, Source: record.Source, Kind: record.Kind,
		Author: record.Author, Text: record.Text, TranslatedText: record.TranslatedText,
		URL: record.URL, PublishedAt: record.PublishedAt, Media: media,
		Metadata: cloneStringMap(record.Metadata), Status: record.Status, TaskID: record.TaskID,
		ErrorCode: record.ErrorCode, CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt,
	}
}

func (s *ArchiveStore) MarkBaseline(externalKey string) error {
	return s.updateStatus(externalKey, ArchiveBaseline, "", "")
}

func (s *ArchiveStore) MarkTaskPending(externalKey string) error {
	return s.updateStatus(externalKey, ArchiveTaskPending, "", "")
}

func (s *ArchiveStore) MarkTaskCreated(externalKey, taskID string) error {
	return s.updateStatus(externalKey, ArchiveTaskCreated, strings.TrimSpace(taskID), "")
}

func (s *ArchiveStore) MarkTaskFailed(externalKey, code string) error {
	return s.updateStatus(externalKey, ArchiveTaskFailed, "", safeArchiveCode(code))
}

func (s *ArchiveStore) MarkUnrouted(externalKey string) error {
	return s.updateStatus(externalKey, ArchiveUnrouted, "", "no_route")
}

func (s *ArchiveStore) MarkReplayCached(externalKey string) error {
	return s.updateStatus(externalKey, ArchiveReplayCached, "", "")
}

func (s *ArchiveStore) MediaPaths(record ArchiveRecord) ([]string, error) {
	if s == nil {
		return nil, errors.New("archive store is not configured")
	}
	paths := make([]string, 0, len(record.Media))
	for _, item := range record.Media {
		if item.LocalPath == "" {
			paths = append(paths, "")
			continue
		}
		path, err := s.resolveManagedPath(item.LocalPath)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			paths = append(paths, "")
			continue
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (s *ArchiveStore) updateStatus(externalKey string, status ArchiveStatus, taskID, code string) error {
	if s.sqlite != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		record, ok, err := s.Get(externalKey)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("archive record not found")
		}
		if status == ArchiveBaseline && (record.Status != ArchiveDiscovered || strings.TrimSpace(record.TaskID) != "") {
			return nil
		}
		record.Status = status
		record.TaskID = taskID
		record.ErrorCode = code
		record.UpdatedAt = time.Now().UTC()
		return s.putRecord(record)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimSpace(externalKey)
	record, ok := s.records[key]
	if !ok {
		return errors.New("archive record not found")
	}
	// A silent baseline may initialize only a new discovery. Rebuilding a
	// cursor must not erase task, replay, import, or failed-delivery evidence.
	if status == ArchiveBaseline && (record.Status != ArchiveDiscovered || strings.TrimSpace(record.TaskID) != "") {
		return nil
	}
	record.Status = status
	record.TaskID = taskID
	record.ErrorCode = code
	record.UpdatedAt = time.Now().UTC()
	s.records[key] = record
	return s.saveLocked()
}

// MarkLiveNotified persists a live-session notification claim before it is
// queued. The archive external key is stable across polls and process restarts.
func (s *ArchiveStore) MarkLiveNotified(externalKey string) (bool, error) {
	if s == nil {
		return false, errors.New("archive store is not configured")
	}
	if s.sqlite != nil {
		claimed, err := s.sqlite.ClaimCollectorArchiveLiveNotice(context.Background(), strings.TrimSpace(externalKey), time.Now().UTC())
		if err != nil || claimed {
			return claimed, err
		}
		_, found, err := s.Get(externalKey)
		if err != nil {
			return false, err
		}
		if !found {
			return false, errors.New("archive record not found")
		}
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimSpace(externalKey)
	record, ok := s.records[key]
	if !ok {
		return false, errors.New("archive record not found")
	}
	if record.LiveNotified {
		return false, nil
	}
	record.LiveNotified = true
	record.UpdatedAt = time.Now().UTC()
	s.records[key] = record
	if err := s.saveLocked(); err != nil {
		record.LiveNotified = false
		s.records[key] = record
		return false, err
	}
	return true, nil
}

func (s *ArchiveStore) load() error {
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("read archive")
	}
	defer file.Close()
	decoder := media.NewRecordDecoder(file)
	start, err := decoder.Token()
	if err != nil {
		return errors.New("decode archive")
	}
	if start == nil {
		return errors.New("archive must contain a JSON object, not null")
	}
	delim, ok := start.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("decode archive")
	}
	records := make(map[string]ArchiveRecord)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return errors.New("decode archive")
		}
		key, ok := keyToken.(string)
		if !ok {
			return errors.New("decode archive")
		}
		var record ArchiveRecord
		if err := decoder.Decode(&record); err != nil {
			return errors.New("decode archive")
		}
		records[key] = record
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("decode archive")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode archive")
	}
	s.records = records
	return nil
}

func (s *ArchiveStore) saveLocked() error {
	if s.sqlite != nil {
		return nil
	}
	data, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return errors.New("encode archive")
	}
	if err := state.AtomicWriteFile(s.path, data, 0o600); err != nil {
		return errors.New("write archive")
	}
	return nil
}

func (s *ArchiveStore) putRecord(record ArchiveRecord) error {
	if s.sqlite == nil {
		if s.records == nil {
			s.records = map[string]ArchiveRecord{}
		}
		s.records[record.ExternalKey] = record
		return s.saveLocked()
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	source := record.Source.Normalized()
	return s.sqlite.PutCollectorArchive(context.Background(), storepkg.CollectorArchiveRow{ArchiveKey: record.ExternalKey, SourceKey: source.Platform + ":" + source.Account, ContentID: source.ContentID, Status: string(record.Status), TaskID: record.TaskID, RecordJSON: string(raw)})
}

type PostTaskSubmitter interface {
	Submit(context.Context, CollectedPost, []string) (tasks.Record, bool, error)
}

type PostMediaDownloader interface {
	DownloadPostMedia(context.Context, CollectedPost, MediaCandidate, string) error
}

// ReplayCacheObserver receives a post only after its raw media has been
// durably cached. Returning handled=true keeps the source out of the normal
// task route so target-scoped replay accounting remains the sole sender.
type ReplayCacheObserver interface {
	OwnsCachedReplay(CollectedPost) bool
	DeliverCachedReplay(context.Context, CollectedPost) (handled bool, err error)
}

type ArchiveHandlerConfig struct {
	MediaRoot           string
	Now                 func() time.Time
	Translator          Translator
	PostMediaDownloader PostMediaDownloader
	ReplayCache         *ReplayCacheStore
	ReplayObserver      ReplayCacheObserver
	LiveNotifier        func(context.Context, string) error
}

type ArchivePostHandler struct {
	archive        *ArchiveStore
	downloader     *MediaDownloader
	postDownloader PostMediaDownloader
	submitter      PostTaskSubmitter
	mediaRoot      string
	now            func() time.Time
	translator     Translator
	replayCache    *ReplayCacheStore
	replayObserver ReplayCacheObserver
	liveNotifier   func(context.Context, string) error
	personResolver func(platform, accountID string) string
}

func NewArchivePostHandler(archive *ArchiveStore, downloader *MediaDownloader, submitter PostTaskSubmitter, cfg ArchiveHandlerConfig) *ArchivePostHandler {
	mediaRoot := strings.TrimSpace(cfg.MediaRoot)
	if mediaRoot == "" && archive != nil {
		mediaRoot = archive.mediaRoot
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ArchivePostHandler{archive: archive, downloader: downloader, postDownloader: cfg.PostMediaDownloader, submitter: submitter, mediaRoot: mediaRoot, now: cfg.Now, translator: cfg.Translator, replayCache: cfg.ReplayCache, replayObserver: cfg.ReplayObserver, liveNotifier: cfg.LiveNotifier}
}

func (h *ArchivePostHandler) SetReplayCacheObserver(observer ReplayCacheObserver) {
	if h != nil {
		h.replayObserver = observer
	}
}

func (h *ArchivePostHandler) SetPersonResolver(resolve func(platform, accountID string) string) {
	if h != nil {
		h.personResolver = resolve
	}
}

// AlreadySeen is used by the poll summary so repeated archive items do not
// inflate the count of newly discovered content.
func (h *ArchivePostHandler) AlreadySeen(post CollectedPost) bool {
	if h == nil || h.archive == nil {
		return false
	}
	_, found, err := h.archive.Get(post.ExternalKey())
	return err == nil && found
}

func (h *ArchivePostHandler) Handle(ctx context.Context, post CollectedPost, baseline bool) error {
	if h == nil || h.archive == nil || h.submitter == nil {
		return errors.New("archive post handler is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	record, err := h.archive.SaveDiscovered(post, nil)
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(post.Source.Platform), "showroom") && strings.EqualFold(strings.TrimSpace(post.Kind), "live_start") {
		if baseline {
			return h.archive.MarkBaseline(record.ExternalKey)
		}
		if h.liveNotifier == nil {
			return errors.New("Showroom live notifier is not configured")
		}
		claimed, claimErr := h.archive.MarkLiveNotified(record.ExternalKey)
		if claimErr != nil || !claimed {
			return claimErr
		}
		person := strings.TrimSpace(post.Author)
		if h.personResolver != nil {
			if bound := strings.TrimSpace(h.personResolver(post.Source.Platform, post.Source.Account)); bound != "" {
				person = bound
			}
		}
		if person == "" {
			person = strings.TrimSpace(post.Text)
		}
		if person == "" {
			person = strings.TrimSpace(post.Source.Account)
		}
		liveID := strings.TrimSpace(post.Metadata["live_id"])
		if liveID == "" {
			liveID = strings.TrimSpace(post.Source.ContentID)
		}
		message := notifyfmt.Stage(person, "Showroom", "确认开播", "录制编号："+liveID, post.DiscoveredAt)
		if err := h.liveNotifier(ctx, message); err != nil {
			log.Printf("Showroom live notification queue failed source=%s session=%s: %v", post.Source.Account, liveID, err)
		}
		return nil
	}
	if baseline {
		return h.archive.MarkBaseline(record.ExternalKey)
	}
	if record.Status == ArchiveTaskCreated || record.Status == ArchiveReplayCached || record.Status == ArchiveLegacySeen || record.Status == ArchiveLegacyCompleted {
		return nil
	}
	if h.translator != nil {
		translated, translateErr := h.translate(ctx, post)
		if translateErr == nil {
			post = translated
		} else {
			if post.Metadata == nil {
				post.Metadata = map[string]string{}
			}
			post.Metadata["translation_status"] = "failed"
		}
		if _, err := h.archive.SaveDiscovered(post, nil); err != nil {
			return err
		}
	}
	mediaPaths, err := h.ensureMedia(ctx, post, record)
	if err != nil {
		_ = h.archive.MarkTaskFailed(record.ExternalKey, "media_download_failed")
		return err
	}
	if h.replayCache != nil {
		if err := h.replayCache.Store(post, mediaPaths); err != nil {
			_ = h.archive.MarkTaskFailed(record.ExternalKey, "replay_cache_failed")
			return err
		}
	}
	if h.replayObserver != nil && h.replayObserver.OwnsCachedReplay(post) {
		_, observerErr := h.replayObserver.DeliverCachedReplay(ctx, post)
		if observerErr != nil {
			_ = h.archive.MarkTaskFailed(record.ExternalKey, "replay_delivery_failed")
			return wrapReplayDeliveryError(observerErr)
		}
		return h.archive.MarkReplayCached(record.ExternalKey)
	}
	if err := h.archive.MarkTaskPending(record.ExternalKey); err != nil {
		return err
	}
	taskRecord, _, err := h.submitter.Submit(ctx, post, mediaPaths)
	if err != nil {
		if errors.Is(err, ErrNoRoute) {
			return h.archive.MarkUnrouted(record.ExternalKey)
		}
		_ = h.archive.MarkTaskFailed(record.ExternalKey, "task_submission_failed")
		return err
	}
	taskID := taskRecord.ID
	if taskID == "" {
		taskID = record.ExternalKey
	}
	return h.archive.MarkTaskCreated(record.ExternalKey, taskID)
}

// PrepareReplay stores a source post and makes its media available for an
// explicit historical replay. Unlike Handle it never creates a normal task:
// replay delivery is target-scoped and is acknowledged by ReplayStore only
// after Telegram accepts the complete message.
func (h *ArchivePostHandler) PrepareReplay(ctx context.Context, post CollectedPost) (CollectedPost, []string, error) {
	if h == nil || h.archive == nil {
		return CollectedPost{}, nil, errors.New("archive post handler is not configured")
	}
	if err := ctx.Err(); err != nil {
		return CollectedPost{}, nil, err
	}
	record, err := h.archive.SaveDiscovered(post, nil)
	if err != nil {
		return CollectedPost{}, nil, err
	}
	if h.translator != nil {
		if translated, translateErr := h.translate(ctx, post); translateErr == nil {
			post = translated
		} else {
			if post.Metadata == nil {
				post.Metadata = map[string]string{}
			}
			post.Metadata["translation_status"] = "failed"
		}
		record, err = h.archive.SaveDiscovered(post, nil)
		if err != nil {
			return CollectedPost{}, nil, err
		}
	}
	paths, err := h.ensureMedia(ctx, post, record)
	if err != nil {
		return CollectedPost{}, nil, err
	}
	return post, paths, nil
}

// PrepareReplayMedia caches an original post and its attachments without
// invoking translation or creating a Telegram delivery task.
func (h *ArchivePostHandler) PrepareReplayMedia(ctx context.Context, post CollectedPost) (CollectedPost, []string, error) {
	if h == nil || h.archive == nil {
		return CollectedPost{}, nil, errors.New("archive post handler is not configured")
	}
	if err := ctx.Err(); err != nil {
		return CollectedPost{}, nil, err
	}
	record, err := h.archive.SaveDiscovered(post, nil)
	if err != nil {
		return CollectedPost{}, nil, err
	}
	paths, err := h.ensureMedia(ctx, post, record)
	if err != nil {
		return CollectedPost{}, nil, err
	}
	return post, paths, nil
}

func (h *ArchivePostHandler) translate(ctx context.Context, post CollectedPost) (CollectedPost, error) {
	altTexts := make([]string, 0, len(post.Media))
	for _, media := range post.Media {
		altTexts = append(altTexts, media.AltText)
	}
	result, err := h.translator.Translate(ctx, post.Text, altTexts)
	if err != nil {
		return post, err
	}
	if strings.TrimSpace(result.Text) != "" {
		post.TranslatedText = strings.TrimSpace(result.Text)
	}
	for index, value := range result.AltTexts {
		if index < len(post.Media) && strings.TrimSpace(value) != "" {
			post.Media[index].TranslatedAltText = strings.TrimSpace(value)
		}
	}
	return post, nil
}

func (h *ArchivePostHandler) ensureMedia(ctx context.Context, post CollectedPost, record ArchiveRecord) ([]string, error) {
	if len(post.Media) == 0 {
		return nil, nil
	}
	if h.mediaRoot == "" || !filepath.IsAbs(h.mediaRoot) {
		return nil, errors.New("managed media root is not configured")
	}
	paths, err := h.archive.MediaPaths(record)
	if err != nil {
		return nil, err
	}
	if len(paths) < len(post.Media) {
		paths = append(paths, make([]string, len(post.Media)-len(paths))...)
	}
	for index, media := range post.Media {
		if paths[index] != "" {
			continue
		}
		if strings.TrimSpace(media.LocalPath) != "" {
			managed, err := managedExistingMediaPath(h.mediaRoot, media.LocalPath)
			if err != nil {
				return nil, err
			}
			paths[index] = managed
			continue
		}
		destination, err := managedMediaPathForPost(h.mediaRoot, post, media, index)
		if err != nil {
			return nil, err
		}
		if h.postDownloader != nil {
			if err := h.postDownloader.DownloadPostMedia(ctx, post, media, destination); err != nil {
				return nil, err
			}
		} else {
			if h.downloader == nil || strings.TrimSpace(media.URL) == "" {
				return nil, errors.New("media candidate is unavailable")
			}
			if err := h.downloader.Download(ctx, media.URL, destination); err != nil {
				return nil, err
			}
		}
		paths[index] = destination
	}
	if _, err := h.archive.SaveDiscovered(post, paths); err != nil {
		return nil, err
	}
	return paths, nil
}

func archiveRecordFromPost(post CollectedPost, key, mediaRoot string, localPaths []string, now time.Time) ArchiveRecord {
	media := make([]ArchivedMedia, 0, len(post.Media))
	for index, candidate := range post.Media {
		item := ArchivedMedia{ID: strings.TrimSpace(candidate.ID), Type: safeMediaType(candidate.Type), AltText: strings.TrimSpace(candidate.AltText), TranslatedAltText: strings.TrimSpace(candidate.TranslatedAltText), Fingerprint: strings.TrimSpace(candidate.Fingerprint), Size: candidate.Size}
		if item.Fingerprint == "" {
			item.Fingerprint = mediaFingerprint(candidate)
		}
		if index < len(localPaths) && mediaRoot != "" {
			if relative, err := filepath.Rel(mediaRoot, filepath.Clean(localPaths[index])); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
				item.LocalPath = filepath.ToSlash(relative)
			}
		}
		media = append(media, item)
	}
	return ArchiveRecord{
		ExternalKey: key, Source: post.Source.Normalized(), Kind: strings.TrimSpace(post.Kind),
		Author: strings.TrimSpace(post.Author), Text: strings.TrimSpace(post.Text),
		TranslatedText: strings.TrimSpace(post.TranslatedText), URL: safeSourceURL(post.URL),
		PublishedAt: post.PublishedAt.UTC(), Media: media, Metadata: cloneSafeMetadata(post.Metadata),
		Status: ArchiveDiscovered, CreatedAt: post.DiscoveredAt.UTC(), UpdatedAt: now,
	}
}

func mergeArchivedMedia(previous, current []ArchivedMedia) []ArchivedMedia {
	if len(current) == 0 {
		return append([]ArchivedMedia(nil), previous...)
	}
	merged := make([]ArchivedMedia, 0, len(current))
	for index, item := range current {
		if item.LocalPath == "" && index < len(previous) {
			item.LocalPath = previous[index].LocalPath
		}
		if item.Fingerprint == "" && index < len(previous) {
			item.Fingerprint = previous[index].Fingerprint
		}
		if item.TranslatedAltText == "" && index < len(previous) {
			item.TranslatedAltText = previous[index].TranslatedAltText
		}
		merged = append(merged, item)
	}
	return merged
}

func (s *ArchiveStore) resolveManagedPath(relative string) (string, error) {
	if s.mediaRoot == "" {
		return "", errors.New("archive media root is not configured")
	}
	return safeJoin(s.mediaRoot, filepath.FromSlash(relative))
}

func managedExistingMediaPath(root, candidate string) (string, error) {
	if !filepath.IsAbs(root) {
		return "", errors.New("managed media root must be absolute")
	}
	path := strings.TrimSpace(candidate)
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	path = filepath.Clean(path)
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("existing media path escapes managed root")
	}
	if err := ensurePathWithinRootWithoutSymlinks(root, path); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 {
		return "", errors.New("existing managed media is unavailable")
	}
	return path, nil
}

func managedMediaPathForPost(root string, post CollectedPost, media MediaCandidate, index int) (string, error) {
	platform := strings.ToLower(strings.TrimSpace(post.Source.Platform))
	if platform == "instagram" || platform == "x" {
		account := safeFilePart(strings.TrimPrefix(strings.TrimSpace(post.Source.Account), "@"))
		when := post.PublishedAt
		if when.IsZero() {
			when = post.DiscoveredAt
		}
		if when.IsZero() {
			when = time.Now()
		}
		jst := time.FixedZone("JST", 9*60*60)
		stamp := when.In(jst).Format("20060102_150405")
		idPart := strings.TrimSpace(media.ID)
		if idPart == "" {
			idPart = fmt.Sprintf("%s_%d", strings.TrimSpace(post.Source.ContentID), index+1)
		}
		idPart = safeFilePart(idPart)
		renamed := media
		if account != "" && !strings.HasPrefix(idPart, account+"_") {
			renamed.ID = account + "_" + stamp + "_" + idPart
		}
		return managedMediaPath(root, post.ExternalKey(), renamed, index)
	}
	return managedMediaPath(root, post.ExternalKey(), media, index)
}

func managedMediaPath(root, externalKey string, media MediaCandidate, index int) (string, error) {
	if !filepath.IsAbs(root) {
		return "", errors.New("managed media root must be absolute")
	}
	contentHash := sha256.Sum256([]byte(externalKey))
	directory, err := safeJoin(root, hex.EncodeToString(contentHash[:12]))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", errors.New("create managed media directory")
	}
	if _, err := safeJoin(root, hex.EncodeToString(contentHash[:12])); err != nil {
		return "", err
	}
	base := strings.TrimSpace(media.ID)
	if base == "" {
		base = fmt.Sprintf("media-%d", index)
	}
	base = safeFilePart(base)
	extension := safeMediaType(media.Type)
	if extension == "" {
		extension = "bin"
	}
	path, err := safeJoin(root, filepath.Join(filepath.Base(directory), base+"."+extension))
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("managed media destination is a symlink")
	}
	return path, nil
}

func safeJoin(root, child string) (string, error) {
	root, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", errors.New("resolve managed media root")
	}
	joined := filepath.Clean(filepath.Join(root, child))
	relative, err := filepath.Rel(root, joined)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("managed media path escapes root")
	}
	if err := ensurePathWithinRootWithoutSymlinks(root, joined); err != nil {
		return "", err
	}
	return joined, nil
}

// ensurePathWithinRootWithoutSymlinks rejects an existing symlink/reparse-style
// ancestor before a managed artifact is opened. Missing descendants are allowed
// because callers may create them after this check, then re-check before use.
func ensurePathWithinRootWithoutSymlinks(root, target string) error {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return errors.New("managed media path escapes root")
	}
	if info, err := os.Lstat(root); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("managed media root is a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("inspect managed media root")
	}
	current := root
	parts := strings.Split(relative, string(filepath.Separator))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		// The final path may not exist yet; if it does, it must also not be a symlink.
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			// Once an ancestor is missing, its descendants cannot exist independently.
			break
		}
		if err != nil {
			return errors.New("inspect managed media path")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("managed media path contains a symlink")
		}
	}
	return nil
}

func ensureNoSymlinkAncestors(path string) error {
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	current := string(filepath.Separator)
	if volume != "" {
		current = volume + string(filepath.Separator)
	}
	rest := strings.TrimPrefix(path, current)
	for _, part := range strings.Split(rest, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return errors.New("inspect media path")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("media path contains a symlink")
		}
	}
	return nil
}

func safeSourceURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	query := parsed.Query()
	allowed := url.Values{}
	for _, key := range []string{"v", "id", "video_id", "channel_id", "post", "story"} {
		for _, value := range query[key] {
			if len(value) <= 200 {
				allowed.Add(key, value)
			}
		}
	}
	parsed.User = nil
	parsed.RawQuery = allowed.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

func safeMediaType(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = strings.TrimPrefix(value, ".")
	if len(value) > 10 {
		return ""
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			continue
		}
		return ""
	}
	return value
}

func safeFilePart(raw string) string {
	var builder strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			builder.WriteRune(r)
		}
	}
	value := builder.String()
	if value == "" {
		return "media"
	}
	if len(value) > 80 {
		return value[:80]
	}
	return value
}

func cloneSafeMetadata(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	allowedKeys := map[string]struct{}{
		"channel_id": {}, "quote_url": {}, "repost_of": {}, "live_status": {},
		"room_id": {}, "live_id": {}, "link_account": {}, "link_service": {},
		"room_name": {}, "translation_status": {},
		"tiktok_upload_date": {}, "tiktok_missing_date": {},
		"legacy_source": {}, "legacy_schema_version": {}, "legacy_status": {},
		"legacy_raw_status": {}, "legacy_account_url": {}, "legacy_raw_account_url": {},
		"legacy_video_id": {}, "legacy_date": {}, "legacy_created_at": {},
		"legacy_last_video_date": {}, "legacy_start_date": {}, "legacy_display_state": {},
		"legacy_aid": {}, "legacy_bvid": {}, "legacy_bilibili_account_id": {},
		"legacy_bilibili_state": {}, "legacy_bilibili_series_state": {},
		"legacy_bilibili_season_id": {}, "legacy_bilibili_title_prefix": {},
		"legacy_bilibili_tags": {}, "legacy_config_rows": {},
		"legacy_collection_tasks": {}, "legacy_collection_status": {},
		"legacy_collection_season_id": {},
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		lower := strings.ToLower(strings.TrimSpace(key))
		if _, ok := allowedKeys[lower]; !ok || !safeMetadataValue(lower, value) {
			continue
		}
		output[lower] = strings.TrimSpace(value)
	}
	if len(output) == 0 {
		return nil
	}
	return output
}

func safeMetadataValue(key, raw string) bool {
	value := strings.TrimSpace(raw)
	maxLen := 1024
	if key == "legacy_config_rows" || key == "legacy_collection_tasks" {
		maxLen = 8192
	}
	if value == "" || len(value) > maxLen || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	lower := strings.ToLower(value)
	for _, marker := range []string{"bearer ", "basic ", "access_token", "refresh_token", "password", "cookie", "secret", "signature", "sig="} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	if key == "quote_url" || key == "legacy_account_url" || key == "legacy_raw_account_url" {
		return safeSourceURL(value) != ""
	}
	if key == "legacy_config_rows" || key == "legacy_collection_tasks" {
		return true
	}
	return !strings.Contains(lower, "://")
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func cloneArchiveRecord(record ArchiveRecord) ArchiveRecord {
	record.Source = record.Source.Normalized()
	record.Media = append([]ArchivedMedia(nil), record.Media...)
	record.Metadata = cloneStringMap(record.Metadata)
	return record
}

func archiveRecordID(key string) string {
	hash := sha256.Sum256([]byte(key))
	return "archive-" + hex.EncodeToString(hash[:12])
}

func mediaFingerprint(media MediaCandidate) string {
	hash := sha256.Sum256([]byte(strings.TrimSpace(media.ID) + "\x00" + safeMediaType(media.Type)))
	return "media-" + hex.EncodeToString(hash[:12])
}

func safeArchiveCode(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "unknown"
	}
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

package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media"
	storepkg "gotobot/internal/store"
	"gotobot/internal/store/state"
)

// ReplayCachedPost is a cached source record together with the verified local
// paths used for delivery. MediaPaths are derived from the managed cache root
// at read time and are never persisted as host-specific absolute paths.
type ReplayCachedPost struct {
	Post       CollectedPost `json:"post"`
	MediaPaths []string      `json:"-"`
	// MediaMissing reports that retention cleanup already removed at least one
	// cached original. Such an entry carries no media paths and must not be
	// delivered; it no longer prevents the rest of the history from loading.
	MediaMissing bool `json:"-"`
}

// ErrReplayMediaMissing marks a cached original removed by retention cleanup.
var ErrReplayMediaMissing = errors.New("cached original media is missing")

// ReplayCacheRoom is the safe cache inventory exposed to the control plane.
// It never contains message text, paths, media URLs, or credentials.
type ReplayCacheRoom struct {
	Platform         string `json:"platform"`
	RoomID           string `json:"room_id"`
	Count            int    `json:"count"`
	MissingPublished int    `json:"missing_published"`
}

// ReplayCacheStore is the boundary between source collection and Telegram
// delivery. A replay reads only this durable cache; it never needs a source
// client, credential, URL, or download operation.
type ReplayCacheStore struct {
	path      string
	mediaRoot string
	mu        sync.RWMutex
	posts     map[string]CollectedPost
	sqlite    *storepkg.Store
}

func NewSQLiteReplayCacheStore(db *storepkg.Store, mediaRoot string) (*ReplayCacheStore, error) {
	if db == nil {
		return nil, errors.New("replay sqlite store is required")
	}
	mediaRoot = strings.TrimSpace(mediaRoot)
	if mediaRoot == "" || !filepath.IsAbs(mediaRoot) {
		return nil, errors.New("collector replay media root must be absolute")
	}
	return &ReplayCacheStore{mediaRoot: filepath.Clean(mediaRoot), sqlite: db, posts: map[string]CollectedPost{}}, nil
}

func NewReplayCacheStore(path, mediaRoot string) (*ReplayCacheStore, error) {
	path = strings.TrimSpace(path)
	mediaRoot = strings.TrimSpace(mediaRoot)
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("collector replay cache path must be absolute")
	}
	if mediaRoot == "" || !filepath.IsAbs(mediaRoot) {
		return nil, errors.New("collector replay media root must be absolute")
	}
	store := &ReplayCacheStore{path: filepath.Clean(path), mediaRoot: filepath.Clean(mediaRoot), posts: map[string]CollectedPost{}}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *ReplayCacheStore) Store(post CollectedPost, mediaPaths []string) error {
	_, err := s.StoreBatch([]ReplayCachedPost{{Post: post, MediaPaths: mediaPaths}})
	return err
}

// StoreBatch validates all supplied original files before changing the cache,
// so an incomplete download cannot create an eligible replay record.
func (s *ReplayCacheStore) StoreBatch(entries []ReplayCachedPost) (int, error) {
	return s.StoreStream(func(write func(ReplayCachedPost) error) error {
		for _, entry := range entries {
			if err := write(entry); err != nil {
				return err
			}
		}
		return nil
	})
}

// StoreStream consumes a local export and publishes only if every record validates.
func (s *ReplayCacheStore) StoreStream(produce func(func(ReplayCachedPost) error) error) (int, error) {
	if s == nil {
		return 0, errors.New("collector replay cache is not configured")
	}
	if s.sqlite != nil {
		count := 0
		ctx := context.Background()
		err := s.sqlite.PutCollectorReplayStream(ctx, func(write func(storepkg.CollectorReplayRow) error) error {
			return produce(func(entry ReplayCachedPost) error {
				post, err := s.prepare(entry.Post, entry.MediaPaths)
				if err != nil {
					return err
				}
				if post.PublishedAt.IsZero() {
					if existing, found, err := s.sqlite.GetCollectorReplay(ctx, post.ExternalKey()); err != nil {
						return err
					} else if found && existing.PublishedAt != 0 {
						post.PublishedAt = time.Unix(0, existing.PublishedAt).UTC()
					}
				}
				raw, err := json.Marshal(post)
				if err != nil {
					return err
				}
				published := int64(0)
				if !post.PublishedAt.IsZero() {
					published = post.PublishedAt.UnixNano()
				}
				source := post.Source
				row := storepkg.CollectorReplayRow{CacheKey: post.ExternalKey(), SourceKey: source.Platform + ":" + source.Account, ContentID: source.ContentID, RecordJSON: string(raw), PublishedAt: published}
				if err := write(row); err != nil {
					return err
				}
				count++
				return nil
			})
		})
		if err != nil {
			return 0, err
		}
		return count, nil
	}
	var prepared []CollectedPost
	if err := produce(func(entry ReplayCachedPost) error {
		post, err := s.prepare(entry.Post, entry.MediaPaths)
		if err != nil {
			return err
		}
		prepared = append(prepared, post)
		return nil
	}); err != nil {
		return 0, err
	}
	if len(prepared) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, post := range prepared {
		key := post.ExternalKey()
		if existing, found := s.posts[key]; found && post.PublishedAt.IsZero() && !existing.PublishedAt.IsZero() {
			post.PublishedAt = existing.PublishedAt
		}
		s.posts[key] = post
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	return len(prepared), nil
}

// Count is intentionally cache-only. It is used before starting a replay so a
// panel click can report an empty cache synchronously instead of attempting a
// hidden source request in a background goroutine.
func (s *ReplayCacheStore) Count(sourceKey, roomID string) (int, error) {
	if s != nil && s.sqlite != nil {
		platform := replaySourcePlatform(sourceKey)
		roomID = normalizeIdentityPart(roomID)
		if platform == "" || roomID == "" {
			return 0, errors.New("replay source key and room are required")
		}
		return s.sqlite.CountCollectorReplayBySource(context.Background(), platform+":"+roomID)
	}
	entries, err := s.List(sourceKey, roomID)
	return len(entries), err
}

// RefreshPublishedAt repairs cache entries with the original source
// timestamp obtained from a historical source read. It intentionally updates
// only PublishedAt; cached text, media, and discovery time remain immutable.
// The caller must filter posts to the configured source/room before calling.
func (s *ReplayCacheStore) RefreshPublishedAt(posts []CollectedPost) (updated, missing int, err error) {
	if s == nil {
		return 0, 0, errors.New("collector replay cache is not configured")
	}
	if s.sqlite != nil {
		for _, post := range posts {
			post.Source = post.Source.Normalized()
			if post.Source.Platform == "" || post.Source.Account == "" {
				continue
			}
			key := post.ExternalKey()
			if key == "" || post.PublishedAt.IsZero() {
				continue
			}
			row, found, readErr := s.sqlite.GetCollectorReplay(context.Background(), key)
			if readErr != nil {
				return 0, 0, readErr
			}
			if !found {
				continue
			}
			var cached CollectedPost
			if err = json.Unmarshal([]byte(row.RecordJSON), &cached); err != nil {
				return 0, 0, err
			}
			if !cached.PublishedAt.IsZero() {
				continue
			}
			cached.PublishedAt = post.PublishedAt.UTC()
			raw, marshalErr := json.Marshal(cached)
			if marshalErr != nil {
				return 0, 0, marshalErr
			}
			changed, updateErr := s.sqlite.UpdateCollectorReplayPublished(context.Background(), key, post.PublishedAt.UnixNano(), string(raw))
			if updateErr != nil {
				return 0, 0, updateErr
			}
			if changed {
				updated++
			}
		}
		stats, err := s.sqlite.ListCollectorReplayRoomStats(context.Background())
		if err != nil {
			return 0, 0, err
		}
		missingSources := make(map[string]struct{})
		for _, post := range posts {
			source := post.Source.Normalized()
			missingSources[source.Platform+":"+source.Account] = struct{}{}
		}
		for source := range missingSources {
			missing += stats[source][1]
		}
		return updated, missing, nil
	}
	affected := make(map[string]struct{})
	updates := make(map[string]time.Time)
	for _, post := range posts {
		post.Source = post.Source.Normalized()
		if post.Source.Platform == "" || post.Source.Account == "" {
			continue
		}
		scope := post.Source.Platform + "\x00" + post.Source.Account
		affected[scope] = struct{}{}
		if key := post.ExternalKey(); key != "" && !post.PublishedAt.IsZero() {
			updates[key] = post.PublishedAt.UTC()
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for key, publishedAt := range updates {
		cached, found := s.posts[key]
		if !found || !cached.PublishedAt.IsZero() {
			continue
		}
		cached.PublishedAt = publishedAt
		s.posts[key] = cached
		updated++
	}
	if updated > 0 {
		if err := s.saveLocked(); err != nil {
			return 0, 0, err
		}
	}
	for key := range affected {
		for _, post := range s.posts {
			identity := post.Source.Normalized()
			if identity.Platform == "" || identity.Account == "" || identity.Platform+"\x00"+identity.Account != key {
				continue
			}
			if post.PublishedAt.IsZero() {
				missing++
			}
		}
	}
	return updated, missing, nil
}

func (s *ReplayCacheStore) Rooms() []ReplayCacheRoom {
	if s == nil {
		return nil
	}
	if s.sqlite != nil {
		stats, err := s.sqlite.ListCollectorReplayRoomStats(context.Background())
		if err != nil {
			return nil
		}
		rooms := make([]ReplayCacheRoom, 0, len(stats))
		for key, stat := range stats {
			platform, room, _ := strings.Cut(key, ":")
			rooms = append(rooms, ReplayCacheRoom{Platform: platform, RoomID: room, Count: stat[0], MissingPublished: stat[1]})
		}
		sort.Slice(rooms, func(i, j int) bool {
			if rooms[i].Platform == rooms[j].Platform {
				return rooms[i].RoomID < rooms[j].RoomID
			}
			return rooms[i].Platform < rooms[j].Platform
		})
		return rooms
	}
	s.mu.RLock()
	counts := make(map[string]int)
	missing := make(map[string]int)
	for _, post := range s.posts {
		identity := post.Source.Normalized()
		if identity.Platform == "" || identity.Account == "" {
			continue
		}
		key := identity.Platform + "\x00" + identity.Account
		counts[key]++
		if post.PublishedAt.IsZero() {
			missing[key]++
		}
	}
	s.mu.RUnlock()
	rooms := make([]ReplayCacheRoom, 0, len(counts))
	for key, count := range counts {
		platform, roomID, _ := strings.Cut(key, "\x00")
		rooms = append(rooms, ReplayCacheRoom{Platform: platform, RoomID: roomID, Count: count, MissingPublished: missing[key]})
	}
	sort.Slice(rooms, func(i, j int) bool {
		if rooms[i].Platform == rooms[j].Platform {
			return rooms[i].RoomID < rooms[j].RoomID
		}
		return rooms[i].Platform < rooms[j].Platform
	})
	return rooms
}

func (s *ReplayCacheStore) List(sourceKey, roomID string) ([]ReplayCachedPost, error) {
	if s == nil {
		return nil, errors.New("collector replay cache is not configured")
	}
	platform := replaySourcePlatform(sourceKey)
	roomID = normalizeIdentityPart(roomID)
	if platform == "" || roomID == "" {
		return nil, errors.New("replay source key and room are required")
	}
	if s.sqlite != nil {
		rows, err := s.sqlite.ListCollectorReplayBySource(context.Background(), platform+":"+roomID)
		if err != nil {
			return nil, err
		}
		posts := make([]CollectedPost, 0, len(rows))
		for _, row := range rows {
			var post CollectedPost
			if err := json.Unmarshal([]byte(row.RecordJSON), &post); err != nil {
				return nil, err
			}
			posts = append(posts, cloneReplayCachedPost(post))
		}
		sort.Slice(posts, func(i, j int) bool {
			left, right := posts[i].PublishedAt, posts[j].PublishedAt
			if left.Equal(right) {
				return posts[i].ExternalKey() < posts[j].ExternalKey()
			}
			if left.IsZero() {
				return false
			}
			if right.IsZero() {
				return true
			}
			return left.Before(right)
		})
		return s.replayEntries(posts)
	}
	s.mu.RLock()
	posts := make([]CollectedPost, 0)
	for _, post := range s.posts {
		identity := post.Source.Normalized()
		if identity.Platform == platform && identity.Account == roomID {
			posts = append(posts, cloneReplayCachedPost(post))
		}
	}
	s.mu.RUnlock()
	sort.Slice(posts, func(i, j int) bool {
		left, right := posts[i].PublishedAt, posts[j].PublishedAt
		if left.Equal(right) {
			return posts[i].ExternalKey() < posts[j].ExternalKey()
		}
		// A missing source timestamp is not evidence that a post is older.
		// Keep dated history first so a newly discovered undated post cannot
		// jump ahead of the oldest verified cached message.
		if left.IsZero() {
			return false
		}
		if right.IsZero() {
			return true
		}
		return left.Before(right)
	})
	return s.replayEntries(posts)
}

// replayEntries resolves cached media for every post. A cleaned-up original
// only marks its own entry; invalid or escaping paths still fail the listing.
func (s *ReplayCacheStore) replayEntries(posts []CollectedPost) ([]ReplayCachedPost, error) {
	entries := make([]ReplayCachedPost, 0, len(posts))
	for _, post := range posts {
		paths, err := s.mediaPaths(post)
		if errors.Is(err, ErrReplayMediaMissing) {
			entries = append(entries, ReplayCachedPost{Post: post, MediaMissing: true})
			continue
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, ReplayCachedPost{Post: post, MediaPaths: paths})
	}
	return entries, nil
}

func (s *ReplayCacheStore) prepare(post CollectedPost, mediaPaths []string) (CollectedPost, error) {
	post = cloneReplayCachedPost(post)
	post.Source = post.Source.Normalized()
	if post.ExternalKey() == "" {
		return CollectedPost{}, errors.New("replay cache post has no stable external key")
	}
	if len(post.Media) != len(mediaPaths) {
		return CollectedPost{}, fmt.Errorf("replay cache media paths = %d, want %d", len(mediaPaths), len(post.Media))
	}
	post.URL = ""
	for index := range post.Media {
		relative, err := s.toManagedRelative(mediaPaths[index])
		if err != nil {
			return CollectedPost{}, fmt.Errorf("replay cache media %d: %w", index, err)
		}
		post.Media[index].URL = ""
		post.Media[index].LocalPath = filepath.ToSlash(relative)
	}
	return post, nil
}

func (s *ReplayCacheStore) mediaPaths(post CollectedPost) ([]string, error) {
	paths := make([]string, 0, len(post.Media))
	for index, media := range post.Media {
		path, err := s.fromManagedRelative(media.LocalPath)
		if err != nil {
			return nil, fmt.Errorf("replay cache media %d: %w", index, err)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (s *ReplayCacheStore) toManagedRelative(path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", errors.New("original media path is required")
	}
	resolvedRoot, err := filepath.EvalSymlinks(s.mediaRoot)
	if err != nil {
		return "", fmt.Errorf("resolve managed media root: %w", err)
	}
	resolvedPath, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve original media: %w", err)
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("original media is outside managed cache")
	}
	info, err := os.Lstat(resolvedPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", errors.New("original media is not a regular file")
	}
	return relative, nil
}

func (s *ReplayCacheStore) fromManagedRelative(relative string) (string, error) {
	relative = filepath.FromSlash(strings.TrimSpace(relative))
	if relative == "" || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("cached media path is invalid")
	}
	path := filepath.Join(s.mediaRoot, relative)
	return s.managedExistingPath(path)
}

func (s *ReplayCacheStore) managedExistingPath(path string) (string, error) {
	resolvedRoot, err := filepath.EvalSymlinks(s.mediaRoot)
	if err != nil {
		return "", fmt.Errorf("resolve managed media root: %w", err)
	}
	resolvedPath, err := filepath.EvalSymlinks(filepath.Clean(path))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrReplayMediaMissing
	}
	if err != nil {
		return "", errors.New("cached original media is unreadable")
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("cached media escaped managed cache")
	}
	info, err := os.Lstat(resolvedPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrReplayMediaMissing
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", errors.New("cached original media is not a regular file")
	}
	return resolvedPath, nil
}

func (s *ReplayCacheStore) load() error {
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read collector replay cache: %w", err)
	}
	defer file.Close()
	posts, err := media.ReadJSONObject[CollectedPost](file)
	if err != nil {
		return fmt.Errorf("decode collector replay cache: %w", err)
	}
	if posts != nil {
		s.posts = posts
	}
	return nil
}

func (s *ReplayCacheStore) saveLocked() error {
	data, err := json.MarshalIndent(s.posts, "", "  ")
	if err != nil {
		return err
	}
	return state.AtomicWriteFile(s.path, data, 0o600)
}

func replaySourcePlatform(sourceKey string) string {
	sourceKey = strings.ToLower(strings.TrimSpace(sourceKey))
	if before, _, found := strings.Cut(sourceKey, ":"); found {
		return normalizeIdentityPart(before)
	}
	return normalizeIdentityPart(sourceKey)
}

func cloneReplayCachedPost(post CollectedPost) CollectedPost {
	post.Source = post.Source.Normalized()
	post.Media = append([]MediaCandidate(nil), post.Media...)
	if post.Metadata != nil {
		metadata := make(map[string]string, len(post.Metadata))
		for key, value := range post.Metadata {
			metadata[key] = value
		}
		post.Metadata = metadata
	}
	return post
}

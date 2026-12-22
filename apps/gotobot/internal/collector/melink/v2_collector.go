package melink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	collectors "gotobot/internal/collector"
)

const (
	defaultV2PageSize     = 50
	defaultV2MaxPages     = 100
	v2MaxRememberedIDs    = 512
)

// V2CollectorConfig configures the LINK 2.x SourceCollector adapter.
type V2CollectorConfig struct {
	Platform  string
	AccountID string
	Client    *V2Client
	RoomIDs   []string // UUIDs only; numeric legacy IDs are rejected as v2 cursors/rooms
	MaxPages  int
	PageSize  int
	Now       func() time.Time
}

// V2SourceCollector adapts one tenant-isolated LINK 2.x V2Client to GoToBot's
// standard collectors.Collector interface while preserving the existing SourceKey.
type V2SourceCollector struct {
	platform        string
	accountID       string
	client          *V2Client
	roomIDs         map[string]struct{}
	roomPollingGate func(platform, roomID string) error
	maxPages        int
	pageSize        int
	now             func() time.Time
}

func NewV2Collector(cfg V2CollectorConfig) (*V2SourceCollector, error) {
	platform := NormalizeService(cfg.Platform)
	accountID := strings.ToLower(strings.TrimSpace(cfg.AccountID))
	if accountID == "" {
		return nil, errors.New("LINK v2 account ID is required")
	}
	if cfg.Client == nil {
		return nil, errors.New("LINK v2 client is required")
	}
	maxPages := cfg.MaxPages
	if maxPages <= 0 {
		maxPages = defaultV2MaxPages
	}
	pageSize := cfg.PageSize
	if pageSize <= 0 {
		pageSize = defaultV2PageSize
	}
	if pageSize > 100 {
		pageSize = 100
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	rooms := make(map[string]struct{}, len(cfg.RoomIDs))
	for _, id := range cfg.RoomIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			rooms[id] = struct{}{}
		}
	}
	return &V2SourceCollector{
		platform:  platform,
		accountID: accountID,
		client:    cfg.Client,
		roomIDs:   rooms,
		maxPages:  maxPages,
		pageSize:  pageSize,
		now:       nowFn,
	}, nil
}

func (c *V2SourceCollector) SourceKey() string {
	if c == nil {
		return ""
	}
	return c.platform + ":" + c.accountID
}

func (c *V2SourceCollector) SetRoomPollingGate(gate func(platform, roomID string) error) {
	if c != nil {
		c.roomPollingGate = gate
	}
}

func (c *V2SourceCollector) RoomPollingConfigured(platform, roomID string) bool {
	if c == nil || c.platform != platform || c.roomPollingGate == nil {
		return false
	}
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return false
	}
	if len(c.roomIDs) == 0 {
		return true
	}
	_, ok := c.roomIDs[roomID]
	return ok
}

type v2SourceCursor struct {
	ProtocolVersion string                  `json:"protocol_version"`
	TenantSlug      string                  `json:"tenant_slug"`
	Rooms           map[string]v2RoomCursor `json:"rooms"`
}

type v2RoomCursor struct {
	SeenIDs           []string  `json:"seen_ids,omitempty"`
	LatestPublishedAt time.Time `json:"latest_published_at,omitempty"`
	ResumeCursor      string    `json:"resume_cursor,omitempty"`
	BaselineReady     bool      `json:"baseline_ready"`
}

func (c *V2SourceCollector) decodeOrBaselineCursor(raw string) (v2SourceCursor, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return v2SourceCursor{
			ProtocolVersion: V2ProtocolVersion,
			TenantSlug:      c.client.Tenant().Slug,
			Rooms:           map[string]v2RoomCursor{},
		}, true, nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return v2SourceCursor{}, false, errors.New("LINK v2 collector cursor is corrupt")
	}
	// If the stored cursor came from legacy v1 (no protocol_version=="v2"),
	// NEVER reuse numeric room/message IDs as v2 cursors; treat as first switch
	// baseline so historical ledger is preserved and old messages are not re-queued.
	var ver string
	if rawVer, ok := probe["protocol_version"]; ok {
		_ = json.Unmarshal(rawVer, &ver)
	}
	if ver != V2ProtocolVersion {
		return v2SourceCursor{
			ProtocolVersion: V2ProtocolVersion,
			TenantSlug:      c.client.Tenant().Slug,
			Rooms:           map[string]v2RoomCursor{},
		}, true, nil
	}
	var cursor v2SourceCursor
	if err := json.Unmarshal([]byte(trimmed), &cursor); err != nil {
		return v2SourceCursor{}, false, errors.New("LINK v2 collector cursor decode failed")
	}
	if cursor.TenantSlug != "" && cursor.TenantSlug != c.client.Tenant().Slug {
		return v2SourceCursor{}, false, fmt.Errorf("LINK v2 cursor tenant mismatch: %q vs %q", cursor.TenantSlug, c.client.Tenant().Slug)
	}
	if cursor.Rooms == nil {
		cursor.Rooms = map[string]v2RoomCursor{}
	}
	return cursor, false, nil
}

// Fetch runs one bounded poll cycle. On the first v2 switch (empty or v1 cursor),
// it builds a read-only baseline without emitting historical posts.
func (c *V2SourceCollector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || c.client == nil {
		return collectors.FetchResult{}, errors.New("LINK v2 collector is not configured")
	}
	if err := ctx.Err(); err != nil {
		return collectors.FetchResult{}, err
	}
	cursor, isFirstV2Switch, err := c.decodeOrBaselineCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	c.client.BeginRun()

	if err := c.client.EnsureInitialLogin(ctx); err != nil {
		return collectors.FetchResult{}, err
	}

	rooms, err := c.client.ListTalkRooms(ctx)
	if err != nil {
		return collectors.FetchResult{}, err
	}

	roomsByID := make(map[string]FanTalkRoom, len(rooms))
	for _, r := range rooms {
		id := strings.TrimSpace(r.Room.TalkRoomUUID)
		if id != "" {
			roomsByID[id] = r
		}
	}
	for configuredID := range c.roomIDs {
		if c.roomPollingGate != nil && c.roomPollingGate(c.platform, configuredID) != nil {
			continue
		}
		room, found := roomsByID[configuredID]
		if !found {
			return collectors.FetchResult{}, &V2Error{
				Stage:   StageRooms,
				Code:    ConnectCodeNotFound,
				Message: fmt.Sprintf("configured room %s not returned by ListTalkRooms", configuredID),
			}
		}
		if !room.Accessible {
			return collectors.FetchResult{}, &V2Error{
				Stage:   StageRooms,
				Code:    ConnectCodePermissionDenied,
				Reason:  "TALK_ROOM_NOT_ACCESSIBLE",
				Message: fmt.Sprintf("configured room %s is not accessible", configuredID),
			}
		}
	}

	posts := make([]collectors.CollectedPost, 0)
	for _, room := range rooms {
		roomID := strings.TrimSpace(room.Room.TalkRoomUUID)
		if roomID == "" || !room.Accessible {
			continue
		}
		if len(c.roomIDs) > 0 {
			if _, ok := c.roomIDs[roomID]; !ok {
				continue
			}
		}
		if c.roomPollingGate != nil && c.roomPollingGate(c.platform, roomID) != nil {
			continue
		}

		rs := cursor.Rooms[roomID]
		baselineOnly := isFirstV2Switch || !rs.BaselineReady
		seen := make(map[string]struct{}, len(rs.SeenIDs))
		for _, id := range rs.SeenIDs {
			seen[id] = struct{}{}
		}
		visitedCursors := map[string]bool{}
		pageCursor := rs.ResumeCursor
		newTimes := map[string]time.Time{}
		newIDs := make([]string, 0)
		completedRoom := true

		for page := 1; page <= c.maxPages; page++ {
			if pageCursor != "" && visitedCursors[pageCursor] {
				// Duplicate opaque cursor: stop safely without looping forever.
				rs.ResumeCursor = ""
				break
			}
			if pageCursor != "" {
				visitedCursors[pageCursor] = true
			}
			resp, err := c.client.ListMessages(ctx, ListMessagesV2Request{
				TalkRoomUUID: roomID,
				OrderBy:      OrderByAtDesc,
				PageSize:     int32(c.pageSize),
				Cursor:       pageCursor,
			})
			if err != nil {
				// Save checkpoint cursor AND already-collected message IDs so resume
				// neither drops progress nor re-emits earlier pages.
				sort.SliceStable(newIDs, func(i, j int) bool {
					li, rj := newTimes[newIDs[i]], newTimes[newIDs[j]]
					if li.Equal(rj) {
						return newIDs[i] < newIDs[j]
					}
					return li.Before(rj)
				})
				rs.SeenIDs = append(rs.SeenIDs, newIDs...)
				if len(rs.SeenIDs) > v2MaxRememberedIDs {
					rs.SeenIDs = append([]string(nil), rs.SeenIDs[len(rs.SeenIDs)-v2MaxRememberedIDs:]...)
				}
				rs.ResumeCursor = pageCursor
				cursor.Rooms[roomID] = rs
				if encoded, encErr := json.Marshal(cursor); encErr == nil {
					return collectors.FetchResult{Cursor: string(encoded), Posts: posts}, err
				}
				return collectors.FetchResult{}, err
			}

			hitKnown := false
			for _, entry := range resp.Entries {
				if entry.Message == nil {
					// Sent fan letters (my_letter) are not artist talk posts.
					continue
				}
				msg := *entry.Message
				msgID := strings.TrimSpace(msg.MessageUUID)
				if msgID == "" {
					continue
				}
				pub := msg.PublishedAt
				if pub.IsZero() {
					pub = entry.At
				}
				if _, exists := seen[msgID]; exists {
					if !baselineOnly && rs.ResumeCursor == "" {
						hitKnown = true
					}
					continue
				}
				seen[msgID] = struct{}{}
				newIDs = append(newIDs, msgID)
				newTimes[msgID] = pub
				if pub.After(rs.LatestPublishedAt) {
					rs.LatestPublishedAt = pub
				}
				if !baselineOnly {
					posts = append(posts, c.postFromV2Message(room, msg, pub))
				}
			}

			// First v2 baseline reads only the newest page to anchor UUIDs/timestamps
			// without backfilling historical messages.
			if baselineOnly {
				rs.BaselineReady = true
				rs.ResumeCursor = ""
				break
			}
			next := resp.NextCursor
			// Empty page with a non-empty next_cursor MUST continue paginating.
			if next == "" {
				rs.ResumeCursor = ""
				break
			}
			if hitKnown {
				rs.ResumeCursor = ""
				break
			}
			if visitedCursors[next] {
				// Server repeated a cursor we already visited: stop safely.
				rs.ResumeCursor = ""
				break
			}
			pageCursor = next
			if page == c.maxPages {
				completedRoom = false
				rs.ResumeCursor = pageCursor
			}
		}

		sort.SliceStable(newIDs, func(i, j int) bool {
			li, rj := newTimes[newIDs[i]], newTimes[newIDs[j]]
			if li.Equal(rj) {
				return newIDs[i] < newIDs[j]
			}
			return li.Before(rj)
		})
		rs.SeenIDs = append(rs.SeenIDs, newIDs...)
		if len(rs.SeenIDs) > v2MaxRememberedIDs {
			rs.SeenIDs = append([]string(nil), rs.SeenIDs[len(rs.SeenIDs)-v2MaxRememberedIDs:]...)
		}
		if completedRoom && rs.ResumeCursor == "" {
			rs.BaselineReady = true
		}
		cursor.Rooms[roomID] = rs
	}

	sort.SliceStable(posts, func(i, j int) bool {
		if posts[i].PublishedAt.Equal(posts[j].PublishedAt) {
			return posts[i].ExternalKey() < posts[j].ExternalKey()
		}
		if posts[i].PublishedAt.IsZero() {
			return false
		}
		if posts[j].PublishedAt.IsZero() {
			return true
		}
		return posts[i].PublishedAt.Before(posts[j].PublishedAt)
	})
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return collectors.FetchResult{}, errors.New("encode LINK v2 collector cursor")
	}
	return collectors.FetchResult{Cursor: string(encoded), Posts: posts}, nil
}

func (c *V2SourceCollector) postFromV2Message(room FanTalkRoom, msg V2Message, pub time.Time) collectors.CollectedPost {
	roomID := strings.TrimSpace(room.Room.TalkRoomUUID)
	author := strings.TrimSpace(room.Room.Artist.Name)
	media := make([]collectors.MediaCandidate, 0, len(msg.Media))
	meta := map[string]string{
		"link_protocol":    V2ProtocolVersion,
		"link_tenant":      c.client.Tenant().Slug,
		"link_account":     c.accountID,
		"link_service":     c.platform,
		"room_id":          roomID,
		"room_name":        author,
		"message_uuid":     msg.MessageUUID,
		"media_degraded":   "false",
		"media_meta_only":  "false",
	}
	anyDegraded := false
	anyMetaOnly := false
	for idx, asset := range msg.Media {
		sel := SelectBestVariant(asset)
		if sel.Degraded {
			anyDegraded = true
		}
		if sel.MetadataOnly {
			anyMetaOnly = true
		}
		rawURL := ""
		if !sel.MetadataOnly {
			rawURL = sel.URL.Reveal()
		}
		media = append(media, collectors.MediaCandidate{
			ID:      sel.AssetUUID,
			Type:    MediaTypeName(sel.MediaType),
			URL:     rawURL,
			AltText: VariantName(sel.Variant),
		})
		prefix := "media_" + strconv.Itoa(idx) + "_"
		meta[prefix+"variant"] = VariantName(sel.Variant)
		meta[prefix+"degraded"] = strconv.FormatBool(sel.Degraded)
		meta[prefix+"metadata_only"] = strconv.FormatBool(sel.MetadataOnly)
	}
	if anyDegraded {
		meta["media_degraded"] = "true"
	}
	if anyMetaOnly {
		meta["media_meta_only"] = "true"
	}
	return collectors.CollectedPost{
		Source: collectors.SourceIdentity{
			Platform:  c.platform,
			Account:   roomID,
			ContentID: strings.TrimSpace(msg.MessageUUID),
		},
		Kind:         "talk_message",
		Author:       author,
		Text:         strings.TrimSpace(msg.Body),
		PublishedAt:  pub,
		Media:        media,
		Metadata:     meta,
		DiscoveredAt: c.now().UTC(),
	}
}

// SwitchPreviewEntry describes one source's readiness for LINK v2 cutover.
type SwitchPreviewEntry struct {
	SourceKey       string         `json:"source_key"`
	TenantSlug      string         `json:"tenant_slug"`
	CurrentProtocol string         `json:"current_protocol"`
	SessionState    V2SessionState `json:"session_state"`
	CanSwitch       bool           `json:"can_switch"`
	ActionRequired  string         `json:"action_required"`
}

// PreviewV2Switch classifies sources in read-only mode without issuing network calls
// or modifying any state file.
func PreviewV2Switch(platform, accountID, protocolVersion string, session V2Session, hasSession bool) SwitchPreviewEntry {
	service := NormalizeService(platform)
	entry := SwitchPreviewEntry{
		SourceKey:       service + ":" + strings.ToLower(strings.TrimSpace(accountID)),
		CurrentProtocol: V2ProtocolVersion,
		SessionState:    SessionStateLoggedOut,
	}
	if pv, err := NormalizeProtocolVersion(protocolVersion); err == nil {
		entry.CurrentProtocol = pv
	}
	if t, err := TenantForService(service); err == nil {
		entry.TenantSlug = t.Slug
	}
	if !hasSession {
		entry.ActionRequired = "needs_official_relogin"
		return entry
	}
	entry.SessionState = session.State
	switch session.State {
	case SessionStateValid:
		entry.CanSwitch = true
		entry.ActionRequired = "ready_baseline_on_first_switch"
	case SessionStateUnknown:
		entry.ActionRequired = "manual_check_unknown_refresh_state"
	case SessionStateSafeStopped:
		entry.ActionRequired = "safe_stopped_needs_manual_recovery"
	default:
		entry.ActionRequired = "needs_official_relogin"
	}
	return entry
}

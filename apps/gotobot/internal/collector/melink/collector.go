package melink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
)

const maxRememberedMessageIDs = 512
const historyMaxPages = 1000
const historyRoomCatalogAllowance = 32

type CollectorConfig struct {
	Platform  string
	AccountID string
	Client    *Client
	RoomIDs   []string
	MaxPages  int
	PageSize  int
	Now       func() time.Time
}

// SourceCollector adapts one authorized LINK account. A room is the
// routing account in the common model; the aggregate account key is used only
// for scheduling and credential selection.
type SourceCollector struct {
	platform  string
	accountID string
	client    *Client
	roomIDs   map[string]struct{}
	// A shared login has one polling schedule, but each public room has its
	// own live Registry switch. Attach only before starting the Runtime.
	roomPollingGate func(platform, roomID string) error
	maxPages        int
	pageSize        int
	now             func() time.Time
}

func NewCollector(cfg CollectorConfig) (*SourceCollector, error) {
	platform := NormalizeService(cfg.Platform)
	accountID := strings.ToLower(strings.TrimSpace(cfg.AccountID))
	if accountID == "" {
		return nil, errors.New("ME LINK account ID is required")
	}
	if cfg.Client == nil {
		return nil, errors.New("ME LINK client is required")
	}
	if cfg.MaxPages <= 0 {
		// A normal poll must be able to drain an outage backlog. Ten pages was
		// enough for the live tail but silently truncated longer gaps.
		cfg.MaxPages = historyMaxPages
	}
	if cfg.PageSize <= 0 {
		cfg.PageSize = 25
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	rooms := make(map[string]struct{}, len(cfg.RoomIDs))
	for _, roomID := range cfg.RoomIDs {
		roomID = strings.TrimSpace(roomID)
		if roomID != "" {
			rooms[roomID] = struct{}{}
		}
	}
	return &SourceCollector{platform: platform, accountID: accountID, client: cfg.Client, roomIDs: rooms, maxPages: cfg.MaxPages, pageSize: cfg.PageSize, now: cfg.Now}, nil
}

func (c *SourceCollector) SourceKey() string {
	if c == nil {
		return ""
	}
	return c.platform + ":" + c.accountID
}

// SetRoomPollingGate is wired once during startup. The callback consults the
// existing Source Registry on each ordinary room scan, not a second state DB.
func (c *SourceCollector) SetRoomPollingGate(gate func(platform, roomID string) error) {
	if c != nil {
		c.roomPollingGate = gate
	}
}

// RoomPollingConfigured distinguishes a controlled real LINK room from the
// aggregate login schedule. A coincidentally equal login/room ID is not proof.
func (c *SourceCollector) RoomPollingConfigured(platform, roomID string) bool {
	return c != nil && c.platform == platform && c.roomPollingGate != nil &&
		strings.TrimSpace(roomID) != "" && c.allowedRoom(roomID)
}

func (c *SourceCollector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	result, err := c.fetch(ctx, stored, 0)
	if err == nil && stored.LastError == "http_403" && stored.ConsecutiveFail == 1 {
		c.client.markManualAuth(false)
	}
	return result, err
}

func (c *SourceCollector) fetch(ctx context.Context, stored collectors.CollectorState, historyRequestBudget int) (collectors.FetchResult, error) {
	if c == nil || c.client == nil {
		return collectors.FetchResult{}, errors.New("ME LINK collector is not configured")
	}
	if err := ctx.Err(); err != nil {
		return collectors.FetchResult{}, err
	}
	recheck := historyRequestBudget == 0 && stored.LastError == "http_403" && stored.ConsecutiveFail == 1
	if c.client.NeedsManualAuth() && !recheck {
		return collectors.FetchResult{}, &collectors.CollectorError{StatusCode: 403, Err: errors.New("LINK source requires manual authentication recovery")}
	}
	if historyRequestBudget > 0 {
		c.client.BeginHistoryRun(historyRequestBudget)
		defer c.client.BeginRun()
	} else if stored.BaselineReady {
		rooms := len(c.roomIDs)
		if rooms < 1 {
			rooms = 1
		}
		c.client.BeginHistoryRun(c.maxPages*rooms + historyRoomCatalogAllowance)
		defer c.client.BeginRun()
	} else {
		c.client.BeginRun()
	}
	cursor, err := decodeCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	rooms := make([]TalkRoom, 0)
	seenRooms := map[string]struct{}{}
	for page := 1; page <= c.maxPages; page++ {
		pageRooms, err := c.client.GetTalkRooms(ctx, page)
		if err != nil {
			return collectors.FetchResult{}, err
		}
		if len(pageRooms) == 0 {
			break
		}
		added := 0
		for _, room := range pageRooms {
			if _, exists := seenRooms[room.ID]; exists {
				continue
			}
			seenRooms[room.ID] = struct{}{}
			rooms = append(rooms, room)
			added++
		}
		// Some deployments ignore the page parameter and repeat page one.
		// Stop on a page that contributes no new room instead of exhausting the
		// per-account request budget.
		if added == 0 {
			break
		}
	}
	if len(c.roomIDs) > 0 {
		roomsByID := make(map[string]TalkRoom, len(rooms))
		for _, room := range rooms {
			roomsByID[room.ID] = room
		}
		for roomID := range c.roomIDs {
			if c.roomPollingGate != nil && c.roomPollingGate(c.platform, roomID) != nil {
				// A disabled room may be absent from the catalog or lose its
				// access grant without blocking OTHER rooms on the shared login.
				// On re-enable, validate it normally before fetching its cursor.
				continue
			}
			room, found := roomsByID[roomID]
			if !found {
				return collectors.FetchResult{}, fmt.Errorf("LINK configured room %s was not returned by talk-room", roomID)
			}
			if !room.Accessible {
				return collectors.FetchResult{}, fmt.Errorf("LINK configured room %s is not accessible", roomID)
			}
		}
	}
	posts := make([]collectors.CollectedPost, 0)
	for _, room := range rooms {
		if !room.Accessible || !c.allowedRoom(room.ID) {
			continue
		}
		if c.roomPollingGate != nil {
			if err := c.roomPollingGate(c.platform, room.ID); err != nil {
				// Do not fetch this room, and do not advance its cursor.
				// Other rooms sharing the login continue independently.
				continue
			}
		}
		roomState := cursor.Rooms[room.ID]
		newMessageTimes := make(map[string]time.Time)
		newMessageIDs := make([]string, 0)
		seen := make(map[string]struct{}, len(roomState.SeenIDs))
		for _, id := range roomState.SeenIDs {
			seen[id] = struct{}{}
		}
		pageStartID := int64(0)
		// Keep the lower time bound stable for the whole scan. Updating this
		// from each page caused the next request to filter out older backlog
		// messages after the first page.
		dateSearchInSecs := latestUnix(roomState.LatestPublishedAt)
		pageStarts := map[int64]struct{}{}
		historyQueue := []int64(nil)
		historyQueued := map[int64]struct{}{}
		if historyRequestBudget > 0 || stored.BaselineReady {
			historyQueue = []int64{0}
			historyQueued[0] = struct{}{}
		}
		for page := 1; page <= c.maxPages; page++ {
			if historyRequestBudget > 0 || stored.BaselineReady {
				if len(historyQueue) == 0 {
					break
				}
				pageStartID = historyQueue[0]
				historyQueue = historyQueue[1:]
			}
			if _, exists := pageStarts[pageStartID]; exists {
				if historyRequestBudget > 0 || stored.BaselineReady {
					continue
				}
				break
			}
			pageStarts[pageStartID] = struct{}{}
			chat, err := c.client.GetChat(ctx, room.ID, ChatRequest{
				Page:             page,
				PageSize:         c.pageSize,
				DateSearchInSecs: dateSearchInSecs,
				PageStartID:      pageStartID,
			})
			if err != nil {
				return collectors.FetchResult{}, fmt.Errorf("LINK room %s: %w", room.ID, err)
			}
			roomState.LastPageStartID = pageStartID
			allAtBoundary := len(chat.Messages) > 0 && dateSearchInSecs > 0
			newIDs := 0
			for _, message := range chat.Messages {
				if message.PublishedAt.IsZero() || message.PublishedAt.Unix() > dateSearchInSecs {
					allAtBoundary = false
				}
				if stored.BaselineReady && dateSearchInSecs > 0 && !message.PublishedAt.IsZero() && message.PublishedAt.Unix() < dateSearchInSecs {
					continue
				}
				contentID := messageID(room.ID, message)
				if contentID == "" {
					continue
				}
				if _, exists := seen[contentID]; exists {
					continue
				}
				seen[contentID] = struct{}{}
				newIDs++
				newMessageTimes[contentID] = message.PublishedAt
				newMessageIDs = append(newMessageIDs, contentID)
				if message.PublishedAt.After(roomState.LatestPublishedAt) {
					roomState.LatestPublishedAt = message.PublishedAt
				}
				posts = append(posts, c.postFromMessage(room, message, contentID))
			}
			if historyRequestBudget > 0 || stored.BaselineReady {
				// Some LINK responses omit nextPageId or return a branch cursor
				// that does not cover the older messages. Queue both the server
				// cursor and the oldest numeric message ID, with a bounded page
				// budget and duplicate-start guard.
				candidates := []int64{chat.NextPageID}
				if historyRequestBudget > 0 || (newIDs > 0 && !allAtBoundary && len(chat.Messages) >= c.pageSize) {
					oldestID := int64(0)
					for _, message := range chat.Messages {
						candidate, parseErr := strconv.ParseInt(strings.TrimSpace(messageID(room.ID, message)), 10, 64)
						if parseErr == nil && candidate > 0 && (oldestID == 0 || candidate < oldestID) {
							oldestID = candidate
						}
					}
					candidates = append(candidates, oldestID)
				}
				if historyRequestBudget <= 0 && (allAtBoundary || (len(chat.Messages) > 0 && newIDs == 0)) {
					candidates = nil
					if allAtBoundary {
						// A cutoff reached on any cursor branch is terminal; do not
						// follow older fallback IDs queued by the prior page.
						historyQueue = nil
					}
				}
				for _, candidate := range candidates {
					if candidate <= 0 || candidate == pageStartID {
						continue
					}
					if _, seenStart := pageStarts[candidate]; seenStart {
						continue
					}
					if _, queued := historyQueued[candidate]; queued {
						continue
					}
					historyQueue = append(historyQueue, candidate)
					historyQueued[candidate] = struct{}{}
				}
				if page == c.maxPages && len(historyQueue) > 0 {
					return collectors.FetchResult{}, fmt.Errorf("LINK room %s history pagination exceeded page limit", room.ID)
				}
				continue
			}
			if page == c.maxPages && chat.NextPageID != 0 {
				return collectors.FetchResult{}, fmt.Errorf("LINK room %s pagination exceeded page limit", room.ID)
			}
			if chat.NextPageID == 0 || chat.NextPageID == pageStartID {
				break
			}
			pageStartID = chat.NextPageID
		}
		// The API returns newest first. Trimming that append order would retain
		// the oldest IDs and immediately resend the newest items after an outage.
		sort.SliceStable(newMessageIDs, func(i, j int) bool {
			left, right := newMessageTimes[newMessageIDs[i]], newMessageTimes[newMessageIDs[j]]
			if left.Equal(right) {
				return newMessageIDs[i] < newMessageIDs[j]
			}
			return left.Before(right)
		})
		roomState.SeenIDs = append(roomState.SeenIDs, newMessageIDs...)
		if len(roomState.SeenIDs) > maxRememberedMessageIDs {
			roomState.SeenIDs = append([]string(nil), roomState.SeenIDs[len(roomState.SeenIDs)-maxRememberedMessageIDs:]...)
		}
		cursor.Rooms[room.ID] = roomState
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
		return collectors.FetchResult{}, errors.New("encode LINK collector cursor")
	}
	return collectors.FetchResult{Cursor: string(encoded), Posts: posts}, nil
}

// FetchHistory intentionally starts from an empty source cursor and raises
// only the pagination ceiling for an operator-confirmed replay. It never
// writes the live cursor; Runtime keeps the source lock while the replay is
// running so normal polling cannot overtake the historical sequence.
func (c *SourceCollector) FetchHistory(ctx context.Context) (collectors.FetchResult, error) {
	if c == nil {
		return collectors.FetchResult{}, errors.New("ME LINK collector is not configured")
	}
	copy := *c
	copy.maxPages = historyMaxPages
	copy.roomPollingGate = nil // explicit operator replay stays independent
	return copy.fetch(ctx, collectors.CollectorState{SourceKey: c.SourceKey()}, copy.historyRequestBudget())
}

// FetchHistorySince reads a cursor-independent history window beginning at
// cutoff. The collector's live cursor is never read or advanced.
func (c *SourceCollector) FetchHistorySince(ctx context.Context, cutoff time.Time) (collectors.FetchResult, error) {
	if c == nil {
		return collectors.FetchResult{}, errors.New("ME LINK collector is not configured")
	}
	if cutoff.IsZero() {
		return collectors.FetchResult{}, errors.New("LINK history cutoff is required")
	}
	cursor := sourceCursor{Rooms: make(map[string]roomCursor, len(c.roomIDs))}
	for roomID := range c.roomIDs {
		cursor.Rooms[roomID] = roomCursor{LatestPublishedAt: cutoff.UTC()}
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		return collectors.FetchResult{}, errors.New("encode LINK history cutoff")
	}
	copy := *c
	copy.maxPages = historyMaxPages
	copy.roomPollingGate = nil // explicit historical replay, not normal polling
	return copy.fetch(ctx, collectors.CollectorState{SourceKey: c.SourceKey(), Cursor: string(encoded), BaselineReady: true}, 0)
}

func (c *SourceCollector) historyRequestBudget() int {
	rooms := len(c.roomIDs)
	if rooms < 1 {
		rooms = 1
	}
	return historyMaxPages*rooms + historyRoomCatalogAllowance
}

func (c *SourceCollector) allowedRoom(roomID string) bool {
	if len(c.roomIDs) == 0 {
		return true
	}
	_, ok := c.roomIDs[roomID]
	return ok
}

func (c *SourceCollector) postFromMessage(room TalkRoom, message ChatMessage, contentID string) collectors.CollectedPost {
	discovered := c.now().UTC()
	return collectors.CollectedPost{
		Source:      collectors.SourceIdentity{Platform: c.platform, Account: room.ID, ContentID: contentID},
		Kind:        "talk_message",
		Author:      message.Author,
		Text:        message.Text,
		PublishedAt: message.PublishedAt,
		Media:       append([]collectors.MediaCandidate(nil), message.Media...),
		Metadata: map[string]string{
			"link_account": c.accountID,
			"link_service": c.platform,
			"room_id":      room.ID,
			"room_name":    room.Name,
		},
		DiscoveredAt: discovered,
	}
}

type sourceCursor struct {
	Rooms map[string]roomCursor `json:"rooms"`
}

type roomCursor struct {
	SeenIDs           []string  `json:"seen_ids,omitempty"`
	LatestPublishedAt time.Time `json:"latest_published_at,omitempty"`
	LastPageStartID   int64     `json:"last_page_start_id,omitempty"`
}

func decodeCursor(raw string) (sourceCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return sourceCursor{Rooms: map[string]roomCursor{}}, nil
	}
	var cursor sourceCursor
	if err := json.Unmarshal([]byte(raw), &cursor); err != nil {
		return sourceCursor{}, errors.New("LINK collector cursor is corrupt")
	}
	if cursor.Rooms == nil {
		cursor.Rooms = map[string]roomCursor{}
	}
	return cursor, nil
}

func messageID(roomID string, message ChatMessage) string {
	if strings.TrimSpace(message.ID) != "" {
		return strings.TrimSpace(message.ID)
	}
	if strings.TrimSpace(message.ChatID) != "" {
		return strings.TrimSpace(message.ChatID)
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte(roomID))
	_, _ = hash.Write([]byte("\x00"))
	_, _ = hash.Write([]byte(message.PublishedAt.UTC().Format(time.RFC3339Nano)))
	_, _ = hash.Write([]byte("\x00"))
	_, _ = hash.Write([]byte(message.Text))
	for _, media := range message.Media {
		_, _ = hash.Write([]byte("\x00" + media.ID + ":" + media.Type))
	}
	return "fallback-" + hex.EncodeToString(hash.Sum(nil)[:12])
}

func latestUnix(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.Unix()
}

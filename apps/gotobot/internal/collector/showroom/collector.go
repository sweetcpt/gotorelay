// Package showroom adds a small native live-state detector while leaving the
// existing Streamlink recorder and delivery worker as the recording path.
package showroom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/restfeed"
	"gotobot/internal/media"
)

type Config struct {
	RoomID      string
	StatusURL   string
	StatusPath  string
	HTTPClient  *http.Client
	MinInterval time.Duration
	TargetURL   string
	Recorder    RecordingStarter
}

type Collector struct {
	native     bool
	resolved   atomic.Uint64
	roomID     string
	statusPath string
	client     *restfeed.Client
	targetURL  string
	recorder   RecordingStarter
}

func NewCollector(cfg Config) (*Collector, error) {
	roomID := strings.TrimSpace(cfg.RoomID)
	if roomID == "" {
		return nil, errors.New("Showroom room ID is required")
	}
	native := strings.TrimSpace(cfg.StatusURL) == ""
	if native {
		if cfg.StatusPath != "" || strings.ContainsAny(roomID, "/?#\\") || roomID == "." || roomID == ".." {
			return nil, errors.New("invalid Showroom room key or missing custom status URL")
		}
		cfg.StatusURL = "https://www.showroom-live.com"
		cfg.TargetURL = cfg.StatusURL + "/r/" + url.PathEscape(roomID)
	}
	if cfg.StatusPath == "" {
		cfg.StatusPath = "/"
	}
	if !strings.HasPrefix(cfg.StatusPath, "/") {
		return nil, errors.New("Showroom status path must start with '/'")
	}
	client, err := restfeed.NewClient(restfeed.Config{BaseURL: cfg.StatusURL, HTTPClient: cfg.HTTPClient, MinInterval: cfg.MinInterval})
	if err != nil {
		return nil, fmt.Errorf("Showroom status client: %w", err)
	}
	return &Collector{native: native, roomID: roomID, statusPath: cfg.StatusPath, client: client, targetURL: strings.TrimSpace(cfg.TargetURL), recorder: cfg.Recorder}, nil
}

func (c *Collector) status(ctx context.Context) (map[string]json.RawMessage, error) {
	c.client.BeginRun()
	path := c.statusPath
	var query url.Values
	if c.native {
		id := c.resolved.Load()
		if id == 0 {
			var room map[string]json.RawMessage
			if err := c.client.GetJSON(ctx, "/api/room/status", url.Values{"room_url_key": {c.roomID}}, &room); err != nil {
				return nil, err
			}
			n, err := strconv.ParseUint(stringValue(room, "room_id"), 10, 64)
			if err != nil || n == 0 {
				return nil, errors.New("invalid Showroom room_id")
			}
			id = n
			c.resolved.Store(id)
		}
		path = "/api/live/live_info"
		query = url.Values{"room_id": {strconv.FormatUint(id, 10)}}
	}
	var raw map[string]json.RawMessage
	if err := c.client.GetJSON(ctx, path, query, &raw); err != nil {
		return nil, err
	}
	raw = flattenData(raw)
	if c.native {
		switch stringValue(raw, "live_status") {
		case "1", "2":
			raw["is_onlive"] = json.RawMessage(strconv.FormatBool(stringValue(raw, "live_status") == "2"))
		default:
			return nil, errors.New("unknown Showroom live_status")
		}
	}
	return raw, nil
}

func (c *Collector) SourceKey() string {
	if c == nil {
		return ""
	}
	return "showroom:" + strings.ToLower(c.roomID)
}

func (c *Collector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || c.client == nil {
		return collectors.FetchResult{}, errors.New("Showroom collector is not configured")
	}
	raw, err := c.status(ctx)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	online, found := boolValue(raw, "is_onlive", "isOnLive", "onlive", "live")
	if !found {
		return collectors.FetchResult{}, errors.New("Showroom response did not contain live status")
	}
	state, err := decodeCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	if !online {
		c.observeAfterExit("")
		state = liveCursor{}
		return collectors.FetchResult{Cursor: encodeCursor(state)}, nil
	}
	liveID := stringValue(raw, "live_id", "liveId", "stream_id", "streamId")
	if liveID == "" {
		started := stringValue(raw, "started_at", "startedAt", "start_time")
		if strings.TrimSpace(started) == "" {
			return collectors.FetchResult{}, errors.New("Showroom active session has neither live ID nor start time")
		}
		hash := sha256.Sum256([]byte(c.roomID + "\x00" + started))
		liveID = "live-" + hex.EncodeToString(hash[:8])
	}
	c.observeAfterExit(liveID)
	if state.LiveID != "" && state.LiveID != liveID {
		state.Reminded = false
	}
	state.LiveID = liveID
	state.WasLive = true
	recordURL := stringValue(raw, "url", "room_url")
	if c.native || recordURL == "" {
		recordURL = c.targetURL
	}
	if c.recorder != nil {
		if err := c.recorder.StartRecording(media.StreamlinkRequest{Site: "showroom", Account: c.roomID, ContentID: liveID, URL: recordURL}); err != nil {
			return collectors.FetchResult{}, fmt.Errorf("start Showroom recording: %w", err)
		}
	}
	if !stored.BaselineReady {
		state.Reminded = true
		return collectors.FetchResult{Cursor: encodeCursor(state)}, nil
	}
	if state.Reminded {
		return collectors.FetchResult{Cursor: encodeCursor(state)}, nil
	}
	state.Reminded = true
	title := stringValue(raw, "title", "room_name", "live_title")
	post := collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "showroom", Account: c.roomID, ContentID: liveID}, Kind: "live_start", Text: title, URL: recordURL, PublishedAt: parseTime(stringValue(raw, "started_at", "startedAt", "start_time")), Metadata: map[string]string{"room_id": c.roomID, "live_id": liveID}, DiscoveredAt: time.Now().UTC()}
	return collectors.FetchResult{Cursor: encodeCursor(state), Posts: []collectors.CollectedPost{post}}, nil
}

func (c *Collector) observeAfterExit(id string) {
	if observer, ok := c.recorder.(interface{ observeAfterExit(string, string) string }); ok {
		if status := observer.observeAfterExit(c.roomID, id); status != "" {
			log.Printf("Showroom interrupted recording follow-up: %s", status)
		}
	}
}

type liveCursor struct {
	LiveID   string `json:"live_id,omitempty"`
	WasLive  bool   `json:"was_live"`
	Reminded bool   `json:"reminded"`
}

func decodeCursor(raw string) (liveCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return liveCursor{}, nil
	}
	var value liveCursor
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return liveCursor{}, errors.New("Showroom live cursor is corrupt")
	}
	return value, nil
}

func encodeCursor(value liveCursor) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func flattenData(raw map[string]json.RawMessage) map[string]json.RawMessage {
	if value, ok := raw["data"]; ok {
		var nested map[string]json.RawMessage
		if json.Unmarshal(value, &nested) == nil {
			for key, item := range nested {
				if _, exists := raw[key]; !exists {
					raw[key] = item
				}
			}
		}
	}
	return raw
}

func boolValue(raw map[string]json.RawMessage, keys ...string) (bool, bool) {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok {
			continue
		}
		var result bool
		if json.Unmarshal(value, &result) == nil {
			return result, true
		}
		text := strings.ToLower(strings.Trim(string(value), `" `))
		if text == "1" || text == "true" || text == "on" {
			return true, true
		}
		if text == "0" || text == "false" || text == "off" {
			return false, true
		}
	}
	return false, false
}

func stringValue(raw map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if value, ok := raw[key]; ok {
			var result string
			if json.Unmarshal(value, &result) == nil {
				return strings.TrimSpace(result)
			}
			return strings.Trim(strings.TrimSpace(string(value)), `"`)
		}
	}
	return ""
}

func parseTime(raw string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

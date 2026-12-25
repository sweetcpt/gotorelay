package tiktoklive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/restfeed"
	"gotobot/internal/media"
)

type CollectorConfig struct {
	Platform          string
	AccountID         string
	RoomID            string
	TargetURL         string
	StatusURL         string
	StatusPath        string
	HTTPClient        *http.Client
	LiveAdapter       media.LiveAdapter
	SessionController SessionController
}

type LiveCollector struct {
	platform   string
	accountID  string
	roomID     string
	targetURL  string
	statusPath string
	client     *restfeed.Client
	adapter    media.LiveAdapter
	sessions   SessionController
}

type liveCursor struct {
	LiveID   string `json:"live_id,omitempty"`
	WasLive  bool   `json:"was_live"`
	Reminded bool   `json:"reminded"`
}

func NewCollector(cfg CollectorConfig) (*LiveCollector, error) {
	platform := strings.ToLower(strings.TrimSpace(cfg.Platform))
	if platform == "" {
		platform = "tiktoklive"
	}
	accountID := strings.ToLower(strings.TrimSpace(cfg.AccountID))
	if accountID == "" {
		return nil, errors.New("live collector account ID is required")
	}
	roomID := strings.TrimSpace(cfg.RoomID)
	if roomID == "" && cfg.LiveAdapter != nil {
		roomID = accountID
	}
	if cfg.LiveAdapter == nil {
		if roomID == "" || strings.TrimSpace(cfg.StatusURL) == "" {
			return nil, errors.New("TikTok Live room and status URL are required")
		}
		if cfg.StatusPath == "" {
			cfg.StatusPath = "/"
		}
		if !strings.HasPrefix(cfg.StatusPath, "/") {
			return nil, errors.New("TikTok Live status path must start with '/'")
		}
		client, err := restfeed.NewClient(restfeed.Config{BaseURL: cfg.StatusURL, HTTPClient: cfg.HTTPClient})
		if err != nil {
			return nil, fmt.Errorf("TikTok Live status client: %w", err)
		}
		return &LiveCollector{platform: platform, accountID: accountID, roomID: roomID, statusPath: cfg.StatusPath, client: client, sessions: cfg.SessionController}, nil
	}
	targetURL := strings.TrimSpace(cfg.TargetURL)
	if targetURL == "" {
		targetURL = accountID
	}
	return &LiveCollector{platform: platform, accountID: accountID, roomID: roomID, targetURL: targetURL, adapter: cfg.LiveAdapter, sessions: cfg.SessionController}, nil
}

func (c *LiveCollector) SourceKey() string {
	if c == nil {
		return ""
	}
	if c.platform == "" {
		return "tiktoklive:" + c.accountID
	}
	return c.platform + ":" + c.accountID
}

func (c *LiveCollector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || (c.client == nil && c.adapter == nil) {
		return collectors.FetchResult{}, errors.New("live collector is not configured")
	}
	if c.adapter != nil {
		return c.fetchWithAdapter(ctx, stored)
	}
	var raw map[string]json.RawMessage
	if err := c.client.GetJSON(ctx, c.statusPath, nil, &raw); err != nil {
		return collectors.FetchResult{}, err
	}
	state, err := decodeLiveCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	online, ok := boolValue(raw, "is_live", "isLive", "onlive", "live")
	if !ok {
		return collectors.FetchResult{}, errors.New("TikTok Live response did not contain live status")
	}
	if !online {
		if state.LiveID != "" && c.sessions != nil {
			c.sessions.Stop(c.accountID, state.LiveID)
		}
		state = liveCursor{}
		return collectors.FetchResult{Cursor: encodeLiveCursor(state)}, nil
	}
	liveID := stringValue(raw, "live_id", "liveId", "room_id", "roomId")
	if liveID == "" {
		return collectors.FetchResult{}, errors.New("TikTok Live response did not contain a live ID")
	}
	streamURL := stringValue(raw, "stream_url", "streamUrl", "play_url", "playUrl", "hls_url", "hlsUrl", "flv_url", "flvUrl")
	if c.sessions == nil {
		return collectors.FetchResult{}, errors.New("TikTok Live recording controller is not configured")
	}
	if !isHTTPStreamURL(streamURL) {
		return collectors.FetchResult{}, errors.New("TikTok Live response did not contain a usable stream URL")
	}
	if state.LiveID != "" && state.LiveID != liveID {
		c.sessions.Stop(c.accountID, state.LiveID)
	}
	info := StreamInfo{
		AccountID: c.accountID,
		RoomID:    c.roomID,
		LiveID:    liveID,
		Title:     stringValue(raw, "title", "live_title"),
		StreamURL: streamURL,
		StartedAt: parseLiveTime(stringValue(raw, "started_at", "startedAt", "start_time")),
	}
	if err := c.sessions.Ensure(info); err != nil {
		return collectors.FetchResult{}, err
	}
	state.LiveID = liveID
	state.WasLive = true
	state.Reminded = true
	// The live-start poll itself does not create a delivery Task. Exactly one
	// task is created after the finalized MP4 reaches the common archive path.
	return collectors.FetchResult{Cursor: encodeLiveCursor(state)}, nil
}

func (c *LiveCollector) fetchWithAdapter(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	probe, err := c.adapter.Probe(ctx, c.targetURL)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	state, err := decodeLiveCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	if !probe.IsLive {
		if state.LiveID != "" && c.sessions != nil {
			c.sessions.Stop(c.accountID, state.LiveID)
		}
		return collectors.FetchResult{Cursor: encodeLiveCursor(liveCursor{})}, nil
	}
	liveID := strings.TrimSpace(probe.LiveID)
	if liveID == "" {
		return collectors.FetchResult{}, errors.New("live probe returned no live ID")
	}
	if c.sessions == nil {
		return collectors.FetchResult{}, errors.New("live recording controller is not configured")
	}
	if !isHTTPStreamURL(probe.StreamURL) {
		return collectors.FetchResult{}, errors.New("live probe returned no usable stream URL")
	}
	if state.LiveID != "" && state.LiveID != liveID {
		c.sessions.Stop(c.accountID, state.LiveID)
	}
	info := StreamInfo{
		AccountID: c.accountID,
		RoomID:    c.roomID,
		LiveID:    liveID,
		Title:     probe.Title,
		StreamURL: probe.StreamURL,
		StartedAt: probe.StartedAt,
	}
	if err := c.sessions.Ensure(info); err != nil {
		return collectors.FetchResult{}, err
	}
	state.LiveID = liveID
	state.WasLive = true
	state.Reminded = true
	return collectors.FetchResult{Cursor: encodeLiveCursor(state)}, nil
}

func parseLiveTime(raw string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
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
		if text == "true" || text == "1" || text == "on" {
			return true, true
		}
		if text == "false" || text == "0" || text == "off" {
			return false, true
		}
	}
	return false, false
}

func stringValue(raw map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok {
			continue
		}
		var result string
		if json.Unmarshal(value, &result) == nil {
			return strings.TrimSpace(result)
		}
		return strings.Trim(strings.TrimSpace(string(value)), `"`)
	}
	return ""
}

func decodeLiveCursor(raw string) (liveCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return liveCursor{}, nil
	}
	var value liveCursor
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return liveCursor{}, errors.New("TikTok Live cursor is corrupt")
	}
	return value, nil
}

func encodeLiveCursor(value liveCursor) string {
	data, _ := json.Marshal(value)
	return string(data)
}

package instagram

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
)

const (
	StreamStories   = "stories"
	StreamFeedReels = "feed_reels"
)

type streamState struct {
	Cursor        string    `json:"cursor,omitempty"`
	BaselineReady bool      `json:"baseline_ready,omitempty"`
	NextPollAt    time.Time `json:"next_poll_at,omitempty"`
}

type streamCursor struct {
	Version int                    `json:"version"`
	Streams map[string]streamState `json:"streams"`
}

// StreamCollector keeps each Instagram stream's discovery cursor and baseline
// independent while sharing the account-level source identity and durable
// Archive/Task ledger. The shared SQLite pool owns gallery-dl leases in pool mode.
type StreamCollector struct {
	accountID  string
	collectors map[string]collectors.Collector
	now        func() time.Time
	intervals  map[string]time.Duration
}

func NewStreamCollector(accountID string, streams map[string]collectors.Collector, now func() time.Time, intervals map[string]time.Duration) (*StreamCollector, error) {
	accountID = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(accountID), "@"))
	if accountID == "" || len(streams) == 0 {
		return nil, errors.New("Instagram streams and account are required")
	}
	if now == nil {
		now = time.Now
	}
	for stream, collector := range streams {
		if (stream != StreamStories && stream != StreamFeedReels) || collector == nil || collector.SourceKey() != "instagram:"+accountID {
			return nil, errors.New("Instagram stream collector identity is invalid")
		}
		if intervals[stream] <= 0 {
			return nil, errors.New("Instagram stream interval is invalid")
		}
	}
	copyCollectors := make(map[string]collectors.Collector, len(streams))
	copyIntervals := make(map[string]time.Duration, len(intervals))
	for key, value := range streams {
		copyCollectors[key] = value
	}
	for key, value := range intervals {
		copyIntervals[key] = value
	}
	return &StreamCollector{accountID: accountID, collectors: copyCollectors, now: now, intervals: copyIntervals}, nil
}

func (c *StreamCollector) SourceKey() string { return "instagram:" + c.accountID }

func (c *StreamCollector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	state := streamCursor{Version: 1, Streams: map[string]streamState{}}
	if strings.TrimSpace(stored.Cursor) != "" {
		if err := json.Unmarshal([]byte(stored.Cursor), &state); err != nil || state.Version != 1 || state.Streams == nil {
			return collectors.FetchResult{}, errors.New("Instagram stream cursor is corrupt")
		}
	}
	keys := make([]string, 0, len(c.collectors))
	for key := range c.collectors {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	posts := make([]collectors.CollectedPost, 0)
	now := c.now().UTC()
	for _, stream := range keys {
		previous := state.Streams[stream]
		if !previous.NextPollAt.IsZero() && now.Before(previous.NextPollAt) {
			continue
		}
		result, err := c.collectors[stream].Fetch(ctx, collectors.CollectorState{Cursor: previous.Cursor, BaselineReady: previous.BaselineReady})
		if errors.Is(err, socialfeed.ErrInstagramDiscoveryAlreadyClaimed) {
			previous.NextPollAt = now.Add(c.nextDelay(stream))
			state.Streams[stream] = previous
			continue
		}
		if err != nil {
			var classified *collectors.CollectorError
			if errors.As(err, &classified) {
				if stream == StreamStories && classified.Code == collectors.ErrCodeStoryUnconfirmed {
					return collectors.FetchResult{}, &collectors.CollectorError{Code: collectors.ErrCodeStoryUnconfirmed, Detail: classified.Detail, Err: errors.New("Instagram 快拍状态未确认，可能暂无快拍或查询服务不可用")}
				}
				return collectors.FetchResult{}, &collectors.CollectorError{
					Code: classified.Code, StatusCode: classified.StatusCode, RetryAfter: classified.RetryAfter,
					Detail: classified.Detail,
					Err:    errors.New("instagram_stream_discovery_failed"),
				}
			}
			return collectors.FetchResult{}, fmt.Errorf("Instagram %s discovery failed", stream)
		}
		previous.Cursor = result.Cursor
		if !previous.BaselineReady {
			// Each stream establishes its own first-observation baseline. A feed
			// stream claimed after Stories has already gone live still cannot backfill.
			previous.BaselineReady = true
		} else {
			posts = append(posts, result.Posts...)
		}
		previous.NextPollAt = now.Add(c.nextDelay(stream))
		state.Streams[stream] = previous
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return collectors.FetchResult{}, errors.New("encode Instagram stream cursor")
	}
	return collectors.FetchResult{Cursor: string(encoded), Posts: posts}, nil
}

func (c *StreamCollector) nextDelay(stream string) time.Duration {
	minimum := c.intervals[stream]
	return minimum + randomDuration(minimum)
}

func randomDuration(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	var raw [8]byte
	if _, err := cryptorand.Read(raw[:]); err == nil {
		return time.Duration(binary.LittleEndian.Uint64(raw[:]) % uint64(max))
	}
	return time.Duration(time.Now().UnixNano() % int64(max))
}

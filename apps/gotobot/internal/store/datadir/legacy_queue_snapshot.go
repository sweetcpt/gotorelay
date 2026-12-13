package datadir

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"gotobot/internal/media"
)

// RedisKeySnapshot stores one DUMP payload so operators can inspect or
// manually replay queue state with redis-cli after review.
type RedisKeySnapshot struct {
	Key        string `json:"key"`
	DUMPBase64 string `json:"dump_base64"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

// RedisSnapshot is the queue evidence stored next to a backup.
type RedisSnapshot struct {
	Schema     int                `json:"schema"`
	State      string             `json:"state"`
	Backend    string             `json:"backend"`
	Addr       string             `json:"addr"`
	DB         int                `json:"db"`
	Queue      string             `json:"queue"`
	CapturedAt time.Time          `json:"captured_at"`
	Keys       []RedisKeySnapshot `json:"keys,omitempty"`
	Error      string             `json:"error,omitempty"`
	Note       string             `json:"note"`
}

const maxLegacyQueueSnapshotBytes = 64 << 20

// VerifyRedisSnapshot validates the exported queue evidence without connecting
// to Redis.
func VerifyRedisSnapshot(path string) (*RedisSnapshot, error) {
	data, err := media.ReadBoundedFile(path, maxLegacyQueueSnapshotBytes)
	if err != nil {
		return nil, err
	}
	var snapshot RedisSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.Schema != SchemaVersion {
		return nil, errors.New("unsupported redis snapshot schema")
	}
	if snapshot.State != "complete" {
		return &snapshot, fmt.Errorf("redis snapshot state is %s", snapshot.State)
	}
	for _, key := range snapshot.Keys {
		if strings.TrimSpace(key.Key) == "" {
			return nil, errors.New("redis snapshot contains an empty key")
		}
		if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(key.DUMPBase64))); err != nil {
			return nil, fmt.Errorf("redis snapshot key %s has an invalid payload", key.Key)
		}
	}
	return &snapshot, nil
}

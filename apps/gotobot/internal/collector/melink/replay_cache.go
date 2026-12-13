package melink

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/media"
)

type talkVaultReplayRoom struct {
	ID   json.RawMessage `json:"id"`
	Name string          `json:"name"`
}

type talkVaultReplayMedia struct {
	ID          json.RawMessage `json:"id"`
	Extension   string          `json:"fileExtension"`
	ContentType string          `json:"contentType"`
	LocalPath   string          `json:"localPath"`
}

type talkVaultReplayMessage struct {
	ID             json.RawMessage        `json:"id"`
	TalkRoomID     json.RawMessage        `json:"talkRoomId"`
	Text           string                 `json:"textContent"`
	Kind           string                 `json:"type"`
	PostedDate     json.Number            `json:"postedDate"`
	PostedUsername string                 `json:"postedUsername"`
	Media          []talkVaultReplayMedia `json:"chatMedia"`
}

// TalkVaultReplayCacheDirectory is the fixed private location where a copied
// talk-vault export is kept beneath the managed collector media root.
func TalkVaultReplayCacheDirectory(mediaRoot, accountID, roomID string) (string, error) {
	mediaRoot = strings.TrimSpace(mediaRoot)
	if mediaRoot == "" || !filepath.IsAbs(mediaRoot) {
		return "", errors.New("collector media root must be absolute")
	}
	accountID, err := talkVaultReplayPathSegment(accountID)
	if err != nil {
		return "", fmt.Errorf("talk-vault replay account id: %w", err)
	}
	roomID, err = talkVaultReplayPathSegment(roomID)
	if err != nil {
		return "", fmt.Errorf("talk-vault replay room id: %w", err)
	}
	return filepath.Join(filepath.Clean(mediaRoot), "replay-cache", "melink", accountID, roomID), nil
}

// ImportTalkVaultReplayCache imports a complete local talk-vault room export
// that has already been copied under the managed VPS media root. It reads no
// network endpoint and deliberately ignores signed URLs from the export.
func ImportTalkVaultReplayCache(store *collectors.ReplayCacheStore, directory string) (int, error) {
	if store == nil {
		return 0, errors.New("collector replay cache is not configured")
	}
	directory = strings.TrimSpace(directory)
	if directory == "" || !filepath.IsAbs(directory) {
		return 0, errors.New("talk-vault replay cache directory must be absolute")
	}
	directory = filepath.Clean(directory)
	room, err := readTalkVaultReplayRoom(filepath.Join(directory, "info.json"))
	if err != nil {
		return 0, err
	}
	roomID, err := talkVaultReplayID(room.ID)
	if err != nil {
		return 0, fmt.Errorf("talk-vault replay room id: %w", err)
	}
	roomName := strings.TrimSpace(room.Name)
	messages, err := os.Open(filepath.Join(directory, "messages.json"))
	if err != nil {
		return 0, fmt.Errorf("read talk-vault message export: %w", err)
	}
	defer messages.Close()
	return store.StoreStream(func(write func(collectors.ReplayCachedPost) error) error {
		err := media.WalkJSONArray(messages, func(index int, message talkVaultReplayMessage) error {
			contentID, err := talkVaultReplayID(message.ID)
			if err != nil {
				return fmt.Errorf("talk-vault replay message %d id: %w", index, err)
			}
			messageRoomID, err := talkVaultReplayID(message.TalkRoomID)
			if err != nil {
				return fmt.Errorf("talk-vault replay message %s room id: %w", contentID, err)
			}
			if messageRoomID != roomID {
				return fmt.Errorf("talk-vault replay message %s belongs to room %s, want %s", contentID, messageRoomID, roomID)
			}
			publishedAt, err := talkVaultReplayTime(message.PostedDate)
			if err != nil {
				return fmt.Errorf("talk-vault replay message %s timestamp: %w", contentID, err)
			}
			media, paths, err := talkVaultReplayMediaPaths(directory, message.Media)
			if err != nil {
				return fmt.Errorf("talk-vault replay message %s: %w", contentID, err)
			}
			author := strings.TrimSpace(message.PostedUsername)
			if author == "" {
				author = roomName
			}
			kind := strings.TrimSpace(message.Kind)
			if kind == "" {
				kind = "talk_message"
			}
			return write(collectors.ReplayCachedPost{Post: collectors.CollectedPost{
				Source:      collectors.SourceIdentity{Platform: "melink", Account: roomID, ContentID: contentID},
				Kind:        kind,
				Author:      author,
				Text:        strings.TrimSpace(message.Text),
				PublishedAt: publishedAt,
				Media:       media,
				Metadata: map[string]string{
					"link_service": "melink",
					"room_id":      roomID,
					"room_name":    roomName,
				},
				DiscoveredAt: time.Now().UTC(),
			}, MediaPaths: paths})
		})
		if err != nil {
			return fmt.Errorf("decode talk-vault message export: %w", err)
		}
		return nil
	})
}

func readTalkVaultReplayRoom(path string) (talkVaultReplayRoom, error) {
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return talkVaultReplayRoom{}, fmt.Errorf("read talk-vault room export: %w", err)
	}
	var room talkVaultReplayRoom
	if err := json.Unmarshal(data, &room); err != nil {
		return talkVaultReplayRoom{}, fmt.Errorf("decode talk-vault room export: %w", err)
	}
	return room, nil
}

func talkVaultReplayID(raw json.RawMessage) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", err
	}
	switch typed := value.(type) {
	case string:
		if value := strings.TrimSpace(typed); value != "" {
			return value, nil
		}
	case json.Number:
		if value := strings.TrimSpace(typed.String()); value != "" {
			return value, nil
		}
	}
	return "", errors.New("missing id")
}

func talkVaultReplayTime(raw json.Number) (time.Time, error) {
	seconds, err := strconv.ParseInt(strings.TrimSpace(raw.String()), 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, errors.New("missing or invalid unix timestamp")
	}
	if seconds > 10_000_000_000 {
		seconds /= 1000
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func talkVaultReplayMediaPaths(directory string, source []talkVaultReplayMedia) ([]collectors.MediaCandidate, []string, error) {
	media := make([]collectors.MediaCandidate, 0, len(source))
	paths := make([]string, 0, len(source))
	for index, item := range source {
		id, err := talkVaultReplayID(item.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("media %d id: %w", index, err)
		}
		relative := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(item.LocalPath), "\\", "/")))
		if relative == "" || relative == "." || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, nil, fmt.Errorf("media %s has no safe local path", id)
		}
		path := filepath.Join(directory, relative)
		contained, err := filepath.Rel(directory, path)
		if err != nil || contained == ".." || strings.HasPrefix(contained, ".."+string(filepath.Separator)) || filepath.IsAbs(contained) {
			return nil, nil, fmt.Errorf("media %s escaped cache directory", id)
		}
		kind := strings.ToLower(strings.TrimSpace(item.ContentType))
		if kind == "" {
			kind = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(item.Extension), "."))
		}
		media = append(media, collectors.MediaCandidate{ID: id, Type: kind, Fingerprint: id})
		paths = append(paths, path)
	}
	return media, paths, nil
}

func talkVaultReplayPathSegment(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "." || value == ".." || strings.ContainsAny(value, `\\/:`) {
		return "", errors.New("invalid path segment")
	}
	return value, nil
}

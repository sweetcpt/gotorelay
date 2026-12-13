package ops

import (
	"gotobot/internal/media"
	"time"

	"encoding/json"
	"os"
	"strings"

	"gotobot/internal/config/site"
	"gotobot/internal/store/state"
	"gotobot/internal/scheduler/tasks"
)

func (m *CookieManager) savedCheckURL(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkTargets[key]
}

func (m *CookieManager) rememberCheckURL(key, rawURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.checkTargetsErr != nil {
		return m.checkTargetsErr
	}
	if m.checkTargets[key] == rawURL {
		return nil
	}
	if m.checkTargetsFile != "" {
		next := make(map[string]string, len(m.checkTargets)+1)
		for k, v := range m.checkTargets {
			next[k] = v
		}
		next[key] = rawURL
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := state.AtomicWriteFile(m.checkTargetsFile, data, 0o600); err != nil {
			return err
		}
	}
	m.checkTargets[key] = rawURL
	return nil
}

func loadCookieCheckTargets(path string) (map[string]string, error) {
	targets := map[string]string{}
	if path == "" {
		return targets, nil
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if os.IsNotExist(err) {
		return targets, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &targets); err != nil {
		return nil, err
	}
	if targets == nil {
		targets = map[string]string{}
	}
	return targets, nil
}

// Prefer a completed task, with a failed task as fallback. Use creation
// time so this choice does not depend on the ledger traversal order.
func recentCookieVideoURL(walk func(func(tasks.Record) bool) error, platform string) string {
	var completedAt, failedAt time.Time
	var completedURL, failedURL string
	if err := walk(func(record tasks.Record) bool {
		switch record.Status {
		case tasks.StatusDone, tasks.StatusCleaned:
			if completedURL == "" || !record.CreatedAt.Before(completedAt) {
				if candidate := cookieProbeSourceURL(record.Task, platform); candidate != "" {
					completedURL, completedAt = candidate, record.CreatedAt
				}
			}
		case tasks.StatusFailed:
			if failedURL == "" || !record.CreatedAt.Before(failedAt) {
				if candidate := cookieProbeSourceURL(record.Task, platform); candidate != "" {
					failedURL, failedAt = candidate, record.CreatedAt
				}
			}
		}
		return true
	}); err != nil {
		return ""
	}
	if completedURL != "" {
		return completedURL
	}
	return failedURL
}

func cookieProbeSourceURL(task tasks.Task, platform string) string {
	candidate := strings.TrimSpace(task.URL)
	if media, err := site.ParseMCPMedia(candidate); err == nil && media.Platform == platform {
		return media.URL
	}
	source := task.RoutingSource()
	if source.Site != platform || source.ContentID == "" {
		return ""
	}
	switch platform {
	case "youtube":
		candidate = "https://www.youtube.com/watch?v=" + source.ContentID
	case "tiktok":
		candidate = "https://www.tiktok.com/@" + strings.TrimPrefix(source.Account, "@") + "/video/" + source.ContentID
	case "x":
		candidate = "https://x.com/" + strings.TrimPrefix(source.Account, "@") + "/status/" + source.ContentID
	case "bilibili":
		candidate = "https://www.bilibili.com/video/" + source.ContentID
	default:
		candidate = ""
	}
	if media, err := site.ParseMCPMedia(candidate); err == nil && media.Platform == platform {
		return media.URL
	}
	return ""
}

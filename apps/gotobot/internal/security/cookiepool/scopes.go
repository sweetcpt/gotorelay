package cookiepool

import (
	"path/filepath"
	"sort"
	"strings"

	"gotobot/internal/config"
)

var downloadScopes = []Scope{
	{ID: "download.x", Label: "下载 · X", Group: "下载", Domains: []string{"x.com", "twitter.com"}},
	{ID: "download.instagram", Label: "下载 · Instagram", Group: "下载", Domains: []string{"instagram.com"}},
	{ID: "download.youtube", Label: "下载 · YouTube", Group: "下载", Domains: []string{"youtube.com", "google.com"}},
	{ID: "download.tiktok", Label: "下载 · TikTok", Group: "下载", Domains: []string{"tiktok.com"}},
	{ID: "download.bilibili", Label: "下载 · Bilibili", Group: "下载", Domains: []string{"bilibili.com", "b23.tv"}},
	{ID: "download.acfun", Label: "下载 · AcFun", Group: "下载", Domains: []string{"acfun.cn"}},
	{ID: "download.missav", Label: "下载 · MissAV", Group: "下载", Domains: MissAVDomains},
}

func BuildScopes(cfg config.Config) []Scope {
	byID := map[string]Scope{}
	add := func(scope Scope) {
		if strings.TrimSpace(scope.ID) == "" {
			return
		}
		scope.Domains = append([]string(nil), scope.Domains...)
		byID[scope.ID] = scope
	}
	for _, scope := range downloadScopes {
		add(scope)
	}
	if strings.TrimSpace(cfg.IdolMonitorConfigFile) != "" {
		add(Scope{ID: "legacy.x", Label: "监控 · X", Group: "监控", Domains: []string{"x.com", "twitter.com"}})
		add(Scope{ID: "legacy.instagram", Label: "监控 · Instagram", Group: "监控", Domains: []string{"instagram.com"}})
	}
	for _, source := range cfg.CollectorSources {
		platform := strings.ToLower(strings.TrimSpace(source.Platform))
		if platform != "x" && platform != "instagram" && platform != "tiktok" {
			continue
		}
		accountID := strings.TrimSpace(source.AccountID)
		if accountID == "" {
			accountID = strings.TrimSpace(source.RoomID)
		}
		if accountID == "" {
			accountID = "source"
		}
		domains := []string{platform + ".com"}
		if platform == "x" {
			domains = []string{"x.com", "twitter.com"}
		}
		add(Scope{ID: CollectorScopeID(platform, accountID), Label: "原生来源 · " + displayPlatform(platform) + " · " + accountID, Group: "原生来源", Domains: domains})
	}
	out := make([]Scope, 0, len(byID))
	for _, scope := range byID {
		out = append(out, scope)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func CollectorScopeID(platform, accountID string) string {
	return "collector:" + safeScopePart(platform) + ":" + safeScopePart(accountID)
}

func DefaultMigration(cfg config.Config, files []File, scopes []Scope) map[string][]string {
	known := map[string]struct{}{}
	for _, scope := range scopes {
		known[scope.ID] = struct{}{}
	}
	assignments := map[string][]string{}
	add := func(fileID string, scopeID string) {
		if _, ok := known[scopeID]; !ok {
			return
		}
		for _, current := range assignments[fileID] {
			if current == scopeID {
				return
			}
		}
		assignments[fileID] = append(assignments[fileID], scopeID)
	}
	for _, file := range files {
		if !file.Present || file.UsingFallback {
			continue
		}
		switch file.TargetID {
		case "general":
			add(file.ID, "download.x")
			add(file.ID, "download.bilibili")
			add(file.ID, "download.missav")
		case "x":
			add(file.ID, "download.x")
		case "bilibili":
			add(file.ID, "download.bilibili")
		case "acfun":
			add(file.ID, "download.acfun")
		case "missav":
			add(file.ID, "download.missav")
		case "youtube":
			add(file.ID, "download.youtube")
		case "tiktok":
			add(file.ID, "download.tiktok")
		case "instagram":
			add(file.ID, "download.instagram")
		case "legacy-x":
			add(file.ID, "legacy.x")
		case "legacy-instagram":
			add(file.ID, "legacy.instagram")
		}
		for _, source := range cfg.CollectorSources {
			platform := strings.ToLower(strings.TrimSpace(source.Platform))
			if platform != "x" && platform != "instagram" && platform != "tiktok" {
				continue
			}
			cookieRef := strings.TrimSpace(source.CookieRef)
			if cookieRef == "" || !filepath.IsAbs(cookieRef) || !samePath(cookieRef, file.Path) {
				continue
			}
			accountID := strings.TrimSpace(source.AccountID)
			if accountID == "" {
				accountID = strings.TrimSpace(source.RoomID)
			}
			if accountID == "" {
				accountID = "source"
			}
			add(file.ID, CollectorScopeID(platform, accountID))
		}
	}
	for id := range assignments {
		sort.Strings(assignments[id])
	}
	return assignments
}

func displayPlatform(platform string) string {
	switch platform {
	case "x":
		return "X"
	case "instagram":
		return "Instagram"
	case "tiktok":
		return "TikTok"
	default:
		return platform
	}
}

func safeScopePart(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var builder strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			builder.WriteRune(r)
		} else {
			builder.WriteByte('_')
		}
	}
	if builder.Len() == 0 {
		return "source"
	}
	return builder.String()
}

func samePath(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

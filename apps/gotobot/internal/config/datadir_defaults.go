package config

import (
	"os"
	"path/filepath"
	"strings"

	"gotobot/internal/store/datadir"
)

// applyDataDirectoryDefaults maps empty runtime paths onto the unified layout.
// Explicit YAML values always win, so custom deployments keep their paths.
func applyDataDirectoryDefaults(cfg *Config, opts LoadOptions) {
	if root := strings.TrimSpace(opts.DataDir); root != "" {
		layout := datadir.NewLayout(root)
		cfg.DataDir = layout.Root
		if strings.TrimSpace(cfg.WorkDir) == "" {
			cfg.WorkDir = layout.Root
		}
		if strings.TrimSpace(cfg.StateDir) == "" {
			cfg.StateDir = layout.StateDir
		}
		if strings.TrimSpace(cfg.TempDir) == "" {
			cfg.TempDir = layout.TempDir
		}
		if strings.TrimSpace(cfg.DownloadsDir) == "" {
			cfg.DownloadsDir = layout.DownloadsDir
		}
		if strings.TrimSpace(cfg.CollectorMediaDir) == "" {
			cfg.CollectorMediaDir = layout.CollectorMediaDir
		}
		if strings.TrimSpace(cfg.OpsCredentialsDir) == "" {
			cfg.OpsCredentialsDir = filepath.Join(layout.CredentialsDir, "ops")
		}
		autoDetectUnifiedServiceFiles(cfg, layout)
		applyUnifiedCookieDefaults(cfg, layout)
		return
	}
	if !opts.Legacy || strings.TrimSpace(opts.LegacyRoot) == "" {
		return
	}
	root := filepath.Clean(opts.LegacyRoot)
	cfg.DataDir = root
	if strings.TrimSpace(cfg.WorkDir) == "" {
		cfg.WorkDir = root
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		cfg.StateDir = filepath.Join(root, "state")
	}
	if strings.TrimSpace(cfg.TempDir) == "" {
		cfg.TempDir = filepath.Join(root, "temp")
		if !configDirExists(cfg.TempDir) && configDirExists(filepath.Join(root, "tmp")) {
			cfg.TempDir = filepath.Join(root, "tmp")
		}
	}
	if strings.TrimSpace(cfg.DownloadsDir) == "" {
		cfg.DownloadsDir = filepath.Join(root, "downloads")
	}
	if strings.TrimSpace(cfg.CollectorMediaDir) == "" && configDirExists(filepath.Join(root, "collector-media")) {
		cfg.CollectorMediaDir = filepath.Join(root, "collector-media")
	}
	autoDetectLegacyServiceFiles(cfg, root)
}

func autoDetectUnifiedServiceFiles(cfg *Config, layout datadir.Layout) {
	if strings.TrimSpace(cfg.IdolMonitorConfigFile) == "" {
		cfg.IdolMonitorConfigFile = firstConfigFile(
			filepath.Join(layout.MonitorDir, "config.yaml"),
			filepath.Join(layout.ConfigDir, "monitor.yaml"),
		)
	}
	if strings.TrimSpace(cfg.ShowroomConfigFile) == "" {
		cfg.ShowroomConfigFile = firstConfigFile(filepath.Join(layout.ShowroomDir, "config.json"))
	}
	if strings.TrimSpace(cfg.ShowroomDashboardFile) == "" {
		cfg.ShowroomDashboardFile = firstConfigFile(filepath.Join(layout.ShowroomDir, "state", "dashboard.json"))
	}
	if strings.TrimSpace(cfg.ShowroomDeliveryFile) == "" {
		cfg.ShowroomDeliveryFile = firstConfigFile(filepath.Join(layout.ShowroomDir, ".showroom-delivery-pipeline-v1.json"))
	}
	if strings.TrimSpace(cfg.StreamlinkConfigFile) == "" {
		cfg.StreamlinkConfigFile = firstConfigFile(filepath.Join(layout.StreamlinkDir, "config.json"))
	}
	if strings.TrimSpace(cfg.InstagramPoolManifest) == "" && strings.TrimSpace(cfg.InstagramCookiesDir) == "" &&
		configDirExists(filepath.Join(layout.CredentialsDir, "instagram")) {
		cfg.InstagramCookiesDir = filepath.Join(layout.CredentialsDir, "instagram")
	}
}

func autoDetectLegacyServiceFiles(cfg *Config, root string) {
	if strings.TrimSpace(cfg.IdolMonitorConfigFile) == "" {
		cfg.IdolMonitorConfigFile = firstConfigFile(
			filepath.Join(root, "monitor", "config.yaml"),
			filepath.Join(root, "idol-monitor", "config.yaml"),
		)
	}
	if strings.TrimSpace(cfg.ShowroomConfigFile) == "" {
		cfg.ShowroomConfigFile = firstConfigFile(
			filepath.Join(root, "showroom", "config.json"),
			filepath.Join(root, "showroom-recorder", "config", "config.json"),
			filepath.Join(root, "config.json"),
			filepath.Join(root, "config", "config.json"),
		)
	}
	if strings.TrimSpace(cfg.ShowroomDashboardFile) == "" {
		cfg.ShowroomDashboardFile = firstConfigFile(
			filepath.Join(root, "showroom", "state", "dashboard.json"),
			filepath.Join(root, "showroom-recorder", "config", "state", "dashboard.json"),
			filepath.Join(root, "state", "dashboard.json"),
			filepath.Join(root, "config", "state", "dashboard.json"),
		)
	}
	if strings.TrimSpace(cfg.StreamlinkConfigFile) == "" {
		cfg.StreamlinkConfigFile = firstConfigFile(
			filepath.Join(root, "streamlink", "config.json"),
			filepath.Join(root, "streamlink-recorder", "config.json"),
		)
	}
}

func applyUnifiedCookieDefaults(cfg *Config, layout datadir.Layout) {
	roots := []string{layout.CredentialsDir, layout.ConfigDir, layout.StateDir}
	pick := func(names ...string) string {
		for _, root := range roots {
			for _, name := range names {
				path := filepath.Join(root, name)
				if configFileExists(path) {
					return path
				}
			}
		}
		return ""
	}
	if strings.TrimSpace(cfg.GeneralCookies) == "" {
		cfg.GeneralCookies = pick("all-cookies.txt", "cookies.txt")
	}
	if strings.TrimSpace(cfg.YouTubeCookies) == "" {
		cfg.YouTubeCookies = pick("youtube-cookies.txt", "cookies.txt")
	}
	if strings.TrimSpace(cfg.TikTokCookies) == "" {
		cfg.TikTokCookies = pick("tiktok-cookies.txt", "cookies.txt")
	}
}

func firstConfigFile(paths ...string) string {
	for _, path := range paths {
		if configFileExists(path) {
			return path
		}
	}
	return ""
}

func configFileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func configDirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

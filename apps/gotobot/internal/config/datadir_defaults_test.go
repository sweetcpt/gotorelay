package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfigFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadWithUnifiedDataDirFillsEmptyPaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	configPath := filepath.Join(root, "config", "config.yaml")
	writeConfigFixture(t, configPath, "token: fixture\n")
	for _, path := range []string{
		filepath.Join(root, "monitor", "config.yaml"),
		filepath.Join(root, "showroom", "config.json"),
		filepath.Join(root, "streamlink", "config.json"),
		filepath.Join(root, "credentials", "all-cookies.txt"),
		filepath.Join(root, "credentials", "instagram"),
	} {
		if filepath.Ext(path) == "" {
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		writeConfigFixture(t, path, "{}\n")
	}
	cfg, err := LoadWithOptions(configPath, LoadOptions{DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{
		"DataDir":               root,
		"WorkDir":               root,
		"StateDir":              filepath.Join(root, "state"),
		"TempDir":               filepath.Join(root, "tmp"),
		"DownloadsDir":          filepath.Join(root, "media", "downloads"),
		"CollectorMediaDir":     filepath.Join(root, "media", "collector"),
		"OpsCredentialsDir":     filepath.Join(root, "credentials", "ops"),
		"SessionFile":           filepath.Join(root, "state", "session.json"),
		"ShowroomConfigFile":    filepath.Join(root, "showroom", "config.json"),
		"StreamlinkConfigFile":  filepath.Join(root, "streamlink", "config.json"),
		"IdolMonitorConfigFile": filepath.Join(root, "monitor", "config.yaml"),
		"GeneralCookies":        filepath.Join(root, "credentials", "all-cookies.txt"),
		"InstagramCookiesDir":   filepath.Join(root, "credentials", "instagram"),
	}
	actual := map[string]string{
		"DataDir":               cfg.DataDir,
		"WorkDir":               cfg.WorkDir,
		"StateDir":              cfg.StateDir,
		"TempDir":               cfg.TempDir,
		"DownloadsDir":          cfg.DownloadsDir,
		"CollectorMediaDir":     cfg.CollectorMediaDir,
		"OpsCredentialsDir":     cfg.OpsCredentialsDir,
		"SessionFile":           cfg.SessionFile,
		"ShowroomConfigFile":    cfg.ShowroomConfigFile,
		"StreamlinkConfigFile":  cfg.StreamlinkConfigFile,
		"IdolMonitorConfigFile": cfg.IdolMonitorConfigFile,
		"GeneralCookies":        cfg.GeneralCookies,
		"InstagramCookiesDir":   cfg.InstagramCookiesDir,
	}
	for key, want := range expected {
		if actual[key] != want {
			t.Fatalf("%s = %q, want %q", key, actual[key], want)
		}
	}
}

func TestLoadWithExplicitPathsKeepsCustomLocations(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	customState := filepath.Join(base, "custom-state")
	configPath := filepath.Join(root, "config", "config.yaml")
	writeConfigFixture(t, configPath, "state_dir: "+customState+"\ntemp_dir: "+filepath.Join(base, "custom-tmp")+"\n")
	cfg, err := LoadWithOptions(configPath, LoadOptions{DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDir != customState {
		t.Fatalf("custom state_dir was overwritten: %q", cfg.StateDir)
	}
	if cfg.TempDir != filepath.Join(base, "custom-tmp") {
		t.Fatalf("custom temp_dir was overwritten: %q", cfg.TempDir)
	}
	if cfg.SessionFile != filepath.Join(customState, "session.json") {
		t.Fatalf("session file not derived from custom state: %q", cfg.SessionFile)
	}
}

func TestLoadWithSharedInstagramPoolIgnoresDiscoveredCookieDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "credentials", "instagram"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.yaml")
	writeConfigFixture(t, configPath, "instagram_pool_manifest: "+filepath.ToSlash(filepath.Join(root, "pool.json"))+
		"\ninstagram_pool_script: "+filepath.ToSlash(filepath.Join(root, "instagram_pool.py"))+
		"\ninstagram_pool_python: python3\n")
	cfg, err := LoadWithOptions(configPath, LoadOptions{DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InstagramCookiesDir != "" {
		t.Fatalf("auto-detected an unrelated cookie directory in shared-pool mode: %q", cfg.InstagramCookiesDir)
	}
}

func TestLoadWithLegacyRootFillsHistoricalDefaults(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "legacy")
	configPath := filepath.Join(root, "config.yaml")
	writeConfigFixture(t, configPath, "token: fixture\n")
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadWithOptions(configPath, LoadOptions{Legacy: true, LegacyRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != root || cfg.StateDir != filepath.Join(root, "state") ||
		cfg.TempDir != filepath.Join(root, "temp") ||
		cfg.DownloadsDir != filepath.Join(root, "downloads") {
		t.Fatalf("legacy defaults mismatch: %+v", cfg)
	}
}

func TestLoadWithLegacyShowroomRootDetectsRuntimePaths(t *testing.T) {
	for _, tc := range []struct {
		name         string
		configRel    string
		dashboardRel string
	}{
		{name: "flat", configRel: "config.json", dashboardRel: "state/dashboard.json"},
		{name: "nested", configRel: "config/config.json", dashboardRel: "config/state/dashboard.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			configPath := filepath.Join(root, filepath.FromSlash(tc.configRel))
			dashboardPath := filepath.Join(root, filepath.FromSlash(tc.dashboardRel))
			writeConfigFixture(t, configPath, `{"token":"fixture"}`)
			writeConfigFixture(t, dashboardPath, "{}\n")
			if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadWithOptions(configPath, LoadOptions{Legacy: true, LegacyRoot: root})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.TempDir != filepath.Join(root, "tmp") {
				t.Fatalf("TempDir = %q, want runtime tmp directory", cfg.TempDir)
			}
			if cfg.ShowroomConfigFile != configPath {
				t.Fatalf("ShowroomConfigFile = %q, want %q", cfg.ShowroomConfigFile, configPath)
			}
			if cfg.ShowroomDashboardFile != dashboardPath {
				t.Fatalf("ShowroomDashboardFile = %q, want %q", cfg.ShowroomDashboardFile, dashboardPath)
			}
		})
	}
}

func TestLoadWithoutOptionsKeepsLegacyBehavior(t *testing.T) {
	base := t.TempDir()
	configPath := filepath.Join(base, "config.yaml")
	writeConfigFixture(t, configPath, "work_dir: "+base+"\n")
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "" || cfg.StateDir != "" || cfg.TempDir != "" {
		t.Fatalf("plain Load must not inject a data directory: %+v", cfg)
	}
	if cfg.CollectorMediaDir != filepath.Join(base, "collector-media") {
		t.Fatalf("legacy collector media default changed: %q", cfg.CollectorMediaDir)
	}
}

func TestNativeInstagramPoolDoesNotRequirePythonMonitor(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.yaml")
	manifest := filepath.Join(root, "pool.json")
	writeConfigFixture(t, path, "instagram_pool_manifest: "+filepath.ToSlash(manifest)+"\n")
	cfg, err := LoadWithOptions(path, LoadOptions{DataDir: root})
	if err != nil || cfg.InstagramPoolManifest == "" || cfg.InstagramPoolScript != "" || cfg.InstagramCookiesDir != "" {
		t.Fatalf("native configuration unexpectedly requires Python: %v", err)
	}
	writeConfigFixture(t, path, "instagram_pool_manifest: "+filepath.ToSlash(manifest)+"\ninstagram_pool_script: relative.py\n")
	if _, err := LoadWithOptions(path, LoadOptions{DataDir: root}); err == nil {
		t.Fatal("relative credential helper accepted")
	}
}

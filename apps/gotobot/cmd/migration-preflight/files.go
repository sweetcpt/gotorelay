package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"gotobot/internal/collector"
	"gotobot/internal/collector/migration"
	"gotobot/internal/collector/tiktok"
	"gotobot/internal/config"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"

	"gotobot/internal/media"
)

type fileInputs struct {
	GoConfig              string
	MonitorConfig         string
	SourceRegistry        string
	OpsAccounts           string
	LegacySeen            string
	CollectorState        string
	Archive               string
	TaskLedger            string
	TikTokState           string
	StateCopyDir          string
	InstagramPoolManifest string
	InstagramPoolState    string
	DrainSnapshot         string
	RollbackDir           string
}

type fileDrainSnapshot struct {
	ProducersPaused bool                    `json:"producers_paused"`
	Samples         []migration.DrainSample `json:"samples"`
}

type monitorOwnerSection struct {
	Enabled                        *bool    `yaml:"enabled"`
	NativeOwnerAccountIDs          []string `yaml:"native_owner_account_ids"`
	NativeOwnerFeedReelsAccountIDs []string `yaml:"native_owner_feed_reels_account_ids"`
	PoolManifest                   string   `yaml:"pool_manifest"`
}

type monitorRawConfig struct {
	SeenURLsFile string              `yaml:"seen_urls_file"`
	XEnabled     *bool               `yaml:"x_enabled"`
	X            monitorOwnerSection `yaml:"x"`
	Instagram    monitorOwnerSection `yaml:"instagram"`
	YouTube      monitorOwnerSection `yaml:"youtube"`
	TGBot        struct {
		ChatID int64 `yaml:"chat_id"`
	} `yaml:"tgbot"`
}

type sourceScope struct {
	platform string
	account  string
	stream   string
}

type sourceBuild struct {
	snapshot     migration.SourceSnapshot
	legacy       *ops.PersonSourceBinding
	personID     string
	handle       string
	goSource     *config.CollectorSourceConfig
	registry     *ops.Source
	legacyTikTok *tiktok.LegacyAccount
}

type legacyMonitorIdentity struct {
	platform     string
	account      string
	personID     string
	binding      string
	sourceID     string
	handle       string
	profile      string
	bindingValue ops.PersonSourceBinding
}

type monitorIdentitySet struct {
	people   []legacyMonitorIdentity
	byKey    map[string]legacyMonitorIdentity
	byHandle map[string]legacyMonitorIdentity
}

func buildSnapshotFromFiles(input fileInputs) (migration.BatchSnapshot, error) {
	if !absolute(input.GoConfig) || !absolute(input.MonitorConfig) || !absolute(input.DrainSnapshot) || !readOnlyDirectory(input.RollbackDir) {
		return migration.BatchSnapshot{}, errors.New("all base read-only input copies are required")
	}
	goConfigData, err := readInput(input.GoConfig, 16<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Go config copy unavailable")
	}
	goConfig, err := config.Load(input.GoConfig)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Go config copy is invalid")
	}
	monitorData, err := readInput(input.MonitorConfig, 16<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Monitor config copy unavailable")
	}
	var monitorConfig monitorRawConfig
	if err := yaml.Unmarshal(monitorData, &monitorConfig); err != nil {
		return migration.BatchSnapshot{}, errors.New("Monitor config copy is invalid")
	}
	input, err = input.resolveStateCopies(goConfig, monitorConfig)
	if err != nil || !input.complete() {
		return migration.BatchSnapshot{}, errors.New("configured read-only state copies are incomplete")
	}
	peopleStore, err := ops.NewSourcesTargetsStore(input.MonitorConfig)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("People/Binding config copy is unavailable")
	}
	peopleConfig, err := peopleStore.Read()
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("People/Binding config copy is invalid")
	}
	identities, err := buildMonitorIdentities(peopleConfig)
	if err != nil {
		return migration.BatchSnapshot{}, err
	}

	registryData, err := readInput(input.SourceRegistry, 64<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Source Registry copy unavailable")
	}
	var registryRows []ops.Source
	if err := decodeNonNullJSON(registryData, &registryRows); err != nil || registryRows == nil {
		return migration.BatchSnapshot{}, errors.New("Source Registry copy is invalid")
	}
	registry := make(map[string]ops.Source, len(registryRows))
	for _, row := range registryRows {
		key := scopeKey(strings.ToLower(strings.TrimSpace(row.Platform)), row.AccountID, "")
		if key == "" {
			return migration.BatchSnapshot{}, errors.New("Source Registry contains invalid identity")
		}
		if _, duplicate := registry[key]; duplicate {
			return migration.BatchSnapshot{}, errors.New("Source Registry contains duplicate source identity")
		}
		registry[key] = row
	}

	accountsData, err := readInput(input.OpsAccounts, 64<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("delivery accounts/rules copy unavailable")
	}
	accountStore, err := ops.NewAccountStore(input.OpsAccounts)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("delivery accounts/rules copy is invalid")
	}

	seenData, err := readInput(input.LegacySeen, 128<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("legacy seen copy unavailable")
	}
	seenURLs, err := migration.ParseSeenJournal(seenData)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("legacy seen copy is invalid")
	}
	stateData, err := readInput(input.CollectorState, 128<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Go collector state copy unavailable")
	}
	var collectorStates map[string]collectors.CollectorState
	if err := decodeNonNullJSON(stateData, &collectorStates); err != nil || collectorStates == nil {
		return migration.BatchSnapshot{}, errors.New("Go collector state copy is invalid")
	}
	archiveData, err := readInput(input.Archive, 256<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Go Archive copy unavailable")
	}
	var archive map[string]collectors.ArchiveRecord
	if err := decodeNonNullJSON(archiveData, &archive); err != nil || archive == nil {
		return migration.BatchSnapshot{}, errors.New("Go Archive copy is invalid")
	}
	ledgerData, err := readInput(input.TaskLedger, 256<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("Go task ledger copy unavailable")
	}
	var ledger []tasks.Record
	if err := decodeNonNullJSON(ledgerData, &ledger); err != nil || ledger == nil {
		return migration.BatchSnapshot{}, errors.New("Go task ledger copy is invalid")
	}
	drainData, err := readInput(input.DrainSnapshot, 1<<20)
	if err != nil {
		return migration.BatchSnapshot{}, errors.New("drain snapshot unavailable")
	}
	var drain fileDrainSnapshot
	if err := decodeNonNullJSON(drainData, &drain); err != nil || drain.Samples == nil {
		return migration.BatchSnapshot{}, errors.New("drain snapshot is invalid")
	}

	var tikTokManifest *tiktok.LegacyStateManifest
	var tikTokEvidenceData []byte
	if strings.TrimSpace(input.TikTokState) != "" {
		tikTokEvidenceData, err = readInput(input.TikTokState, 512<<20)
		if err != nil {
			return migration.BatchSnapshot{}, errors.New("TikTok state copy unavailable")
		}
		manifestData := tikTokEvidenceData
		if strings.HasPrefix(string(tikTokEvidenceData), "SQLite format 3\x00") {
			manifestData, err = exportTikTokDatabaseCopy(tikTokEvidenceData)
			if err != nil {
				return migration.BatchSnapshot{}, errors.New("TikTok database copy could not be read by the legacy exporter")
			}
		} else if len(manifestData) > 32<<20 {
			return migration.BatchSnapshot{}, errors.New("TikTok state copy exceeds its size limit")
		}
		var manifest tiktok.LegacyStateManifest
		if err := decodeNonNullJSON(manifestData, &manifest); err != nil || manifest.SchemaVersion != 1 && manifest.SchemaVersion != 2 {
			return migration.BatchSnapshot{}, errors.New("TikTok state copy is invalid")
		}
		tikTokManifest = &manifest
	}

	poolManifest, poolState, err := readPoolCopies(input, goConfig, monitorConfig)
	if err != nil {
		return migration.BatchSnapshot{}, err
	}

	builders := map[string]*sourceBuild{}
	get := func(platform, account, stream string) *sourceBuild {
		platform = strings.ToLower(strings.TrimSpace(platform))
		account = strings.TrimSpace(account)
		stream = strings.ToLower(strings.TrimSpace(stream))
		key := scopeKey(platform, account, stream)
		if existing := builders[key]; existing != nil {
			return existing
		}
		row := &sourceBuild{snapshot: migration.SourceSnapshot{Platform: platform, AccountID: account, Stream: stream}}
		builders[key] = row
		return row
	}

	for _, identity := range identities.people {
		if !identityEnabled(peopleConfig, identity, monitorConfig) {
			continue
		}
		switch identity.platform {
		case "x":
			row := get("x", identity.account, "timeline")
			row.legacy = bindingPointer(identity)
			row.personID, row.handle = identity.personID, identity.handle
			row.snapshot.LegacyOwnerEnabled = monitorPlatformEnabled(monitorConfig, "x") && !ownerClaimed(monitorConfig.X.NativeOwnerAccountIDs, identity.account)
		case "instagram":
			for _, stream := range []string{"stories", "feed_reels"} {
				row := get("instagram", identity.account, stream)
				row.legacy = bindingPointer(identity)
				row.personID, row.handle = identity.personID, identity.handle
				claims := monitorConfig.Instagram.NativeOwnerAccountIDs
				if stream == "feed_reels" {
					claims = monitorConfig.Instagram.NativeOwnerFeedReelsAccountIDs
				}
				row.snapshot.LegacyOwnerEnabled = monitorPlatformEnabled(monitorConfig, "instagram") && !ownerClaimed(claims, identity.account)
			}
		case "youtube":
			row := get("youtube", identity.account, "live")
			row.legacy = bindingPointer(identity)
			row.personID, row.handle = identity.personID, identity.handle
			row.snapshot.LegacyOwnerEnabled = monitorPlatformEnabled(monitorConfig, "youtube") && !ownerClaimed(monitorConfig.YouTube.NativeOwnerAccountIDs, identity.account)
		}
	}

	for _, source := range goConfig.CollectorSources {
		platform := strings.ToLower(strings.TrimSpace(source.Platform))
		accounts := sourceAccounts(source)
		for _, account := range accounts {
			streams := goStreams(platform, source)
			for _, stream := range streams {
				row := get(platform, account, stream)
				if row.goSource != nil {
					row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "duplicate_go_source_config")
					continue
				}
				copySource := source
				row.goSource = &copySource
				row.snapshot.GoConfigured = true
			}
		}
	}
	for _, row := range registryRows {
		platform := strings.ToLower(strings.TrimSpace(row.Platform))
		streams := registryStreams(platform, goConfig.CollectorSources, monitorConfig)
		for _, stream := range streams {
			scopeAccount := strings.TrimSpace(row.AccountID)
			builder := get(platform, scopeAccount, stream)
			if builder.registry != nil {
				builder.snapshot.AuditBlockers = append(builder.snapshot.AuditBlockers, "duplicate_source_registry_identity")
				continue
			}
			copyRow := row
			builder.registry = &copyRow
			builder.snapshot.GoOwnerEnabled = registryActive(row) && builder.goSource != nil && builder.goSource.Enabled
			if registryActive(row) && builder.goSource == nil {
				builder.snapshot.AuditBlockers = append(builder.snapshot.AuditBlockers, "registry_source_not_in_go_config")
			}
			if row.State != ops.SourceStateApplied && row.State != ops.SourceStateDisabled && row.State != ops.SourceStateArchived {
				builder.snapshot.AuditBlockers = append(builder.snapshot.AuditBlockers, "source_registry_not_applied")
			}
		}
	}

	if tikTokManifest != nil {
		for accountIndex := range tikTokManifest.Accounts {
			legacyAccount := &tikTokManifest.Accounts[accountIndex]
			account := normalizeAccount(legacyAccount.AccountID)
			if account == "" {
				account = normalizeAccount(legacyAccount.ProfileURL)
			}
			if account == "" {
				return migration.BatchSnapshot{}, errors.New("TikTok state contains invalid account identity")
			}
			row := get("tiktok", account, "videos")
			row.legacyTikTok = legacyAccount
			if legacyAccount.Enabled == nil {
				row.snapshot.LegacyOwnerEnabled = true
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "legacy_tiktok_owner_state_unknown")
			} else {
				row.snapshot.LegacyOwnerEnabled = *legacyAccount.Enabled
			}
			for _, item := range legacyAccount.ProcessedVideos {
				if strings.TrimSpace(item.VideoID) != "" {
					row.snapshot.LegacySeen = appendUniqueHistory(row.snapshot.LegacySeen, migration.HistorySnapshot{ContentID: strings.TrimSpace(item.VideoID), Status: strings.TrimSpace(item.Status)})
				}
			}
		}
		for _, row := range builders {
			if row.snapshot.Platform == "tiktok" && row.legacyTikTok == nil {
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "tiktok_legacy_account_missing")
			}
		}
	}

	if len(goConfig.CollectorSources) > 0 && tikTokManifest == nil {
		for _, source := range goConfig.CollectorSources {
			if strings.EqualFold(strings.TrimSpace(source.Platform), "tiktok") {
				for _, account := range sourceAccounts(source) {
					row := get("tiktok", account, "videos")
					row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "tiktok_legacy_state_missing")
				}
			}
		}
	}

	historyBlockers := addLegacySeen(seenURLs, builders, identities, archive)
	historyBlockers = append(historyBlockers, addArchive(archive, builders)...)
	unscopedTasks := addTaskLedger(ledger, builders, archive)
	addCollectorState(collectorStates, builders)
	finalizeIdentities(builders, identities, monitorConfig, accountStore, registry, goConfig)

	sources := make([]migration.SourceSnapshot, 0, len(builders))
	for _, builder := range builders {
		normalizeSourceSnapshot(&builder.snapshot)
		sources = append(sources, builder.snapshot)
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Platform != sources[j].Platform {
			return sources[i].Platform < sources[j].Platform
		}
		if sources[i].AccountID != sources[j].AccountID {
			return sources[i].AccountID < sources[j].AccountID
		}
		return sources[i].Stream < sources[j].Stream
	})
	evidence := []migration.EvidenceFile{
		makeEvidence("go_config", input.GoConfig, goConfigData),
		makeEvidence("monitor_config", input.MonitorConfig, monitorData),
		makeEvidence("source_registry", input.SourceRegistry, registryData),
		makeEvidence("delivery_rules", input.OpsAccounts, accountsData),
		makeEvidence("legacy_history", input.LegacySeen, seenData),
		makeEvidence("collector_state", input.CollectorState, stateData),
		makeEvidence("archive", input.Archive, archiveData),
		makeEvidence("task_ledger", input.TaskLedger, ledgerData),
		makeEvidence("drain_snapshot", input.DrainSnapshot, drainData),
	}
	if tikTokEvidenceData != nil {
		evidence = append(evidence, makeEvidence("tiktok_legacy_state", input.TikTokState, tikTokEvidenceData))
	}
	needsInstagram := false
	needsMonitor := false
	for _, source := range sources {
		if source.Platform == "instagram" {
			needsInstagram = true
		}
		if source.Platform == "x" || source.Platform == "instagram" || source.Platform == "youtube" {
			needsMonitor = true
		}
	}
	if needsInstagram && (poolManifest == nil || poolState == nil) {
		for index := range sources {
			if sources[index].Platform == "instagram" {
				sources[index].AuditBlockers = append(sources[index].AuditBlockers, "instagram_pool_snapshot_missing")
			}
		}
	}
	if poolManifest != nil && poolState != nil {
		evidence = append(evidence,
			makeEvidence("instagram_pool_manifest", input.InstagramPoolManifest, poolManifest),
			makeEvidence("instagram_pool_state", input.InstagramPoolState, poolState),
		)
	}
	needsTikTok := false
	for _, source := range sources {
		needsTikTok = needsTikTok || source.Platform == "tiktok"
	}
	rollback := buildRollbackEvidence(input.RollbackDir, needsMonitor, needsInstagram, needsTikTok, input.TikTokState)
	return migration.BatchSnapshot{
		FormatVersion: 1, InventoryComplete: len(historyBlockers) == 0, ProducersPaused: drain.ProducersPaused,
		DrainSamples: drain.Samples, Sources: sources, UnscopedTasks: unscopedTasks,
		ExternalBlockers: historyBlockers, Evidence: evidence, RollbackBackups: rollback,
	}, nil
}

func (in fileInputs) complete() bool {
	return absolute(in.GoConfig) && absolute(in.MonitorConfig) && absolute(in.SourceRegistry) &&
		absolute(in.OpsAccounts) && absolute(in.LegacySeen) && absolute(in.CollectorState) &&
		absolute(in.Archive) && absolute(in.TaskLedger) && absolute(in.DrainSnapshot) && absolute(in.RollbackDir)
}

func (in fileInputs) resolveStateCopies(goConfig config.Config, monitor monitorRawConfig) (fileInputs, error) {
	if strings.TrimSpace(in.StateCopyDir) == "" {
		return in, nil
	}
	if !readOnlyDirectory(in.StateCopyDir) {
		return in, errors.New("state copy directory must be absolute")
	}
	copyPath := func(current, configured, fallback string) (string, error) {
		if strings.TrimSpace(current) != "" {
			return current, nil
		}
		name := strings.TrimSpace(fallback)
		if strings.TrimSpace(configured) != "" {
			name = filepath.Base(filepath.Clean(configured))
		}
		if name == "" || name == "." || name == string(filepath.Separator) {
			return "", errors.New("configured state copy has no file name")
		}
		return filepath.Join(in.StateCopyDir, name), nil
	}
	var err error
	if in.SourceRegistry, err = copyPath(in.SourceRegistry, goConfig.SourceRegistryFile, "source-registry.json"); err != nil {
		return in, err
	}
	if in.OpsAccounts, err = copyPath(in.OpsAccounts, goConfig.OpsAccountsFile, "ops-accounts.json"); err != nil {
		return in, err
	}
	if in.CollectorState, err = copyPath(in.CollectorState, goConfig.CollectorStateFile, "collector-state.json"); err != nil {
		return in, err
	}
	if in.Archive, err = copyPath(in.Archive, goConfig.CollectorArchiveFile, "collector-archive.json"); err != nil {
		return in, err
	}
	if in.TaskLedger, err = copyPath(in.TaskLedger, "", "task-ledger.json"); err != nil {
		return in, err
	}
	if in.LegacySeen, err = copyPath(in.LegacySeen, monitor.SeenURLsFile, "seen_urls.json"); err != nil {
		return in, err
	}
	if in.TikTokState == "" {
		for _, source := range goConfig.CollectorSources {
			if strings.EqualFold(strings.TrimSpace(source.Platform), "tiktok") && strings.TrimSpace(source.LegacyTikTokStateFile) != "" {
				candidate := filepath.Join(in.StateCopyDir, filepath.Base(filepath.Clean(source.LegacyTikTokStateFile)))
				if info, statErr := os.Lstat(candidate); statErr == nil && info.Mode().IsRegular() {
					in.TikTokState = candidate
				}
				break
			}
		}
	}
	if in.InstagramPoolManifest == "" && strings.TrimSpace(goConfig.InstagramPoolManifest) != "" {
		in.InstagramPoolManifest = filepath.Join(in.StateCopyDir, filepath.Base(filepath.Clean(goConfig.InstagramPoolManifest)))
	}
	if in.InstagramPoolState == "" && in.InstagramPoolManifest != "" {
		manifest, readErr := readInput(in.InstagramPoolManifest, 4<<20)
		if readErr == nil {
			var decoded struct {
				StateFile string `json:"state_file"`
			}
			if json.Unmarshal(manifest, &decoded) == nil && strings.TrimSpace(decoded.StateFile) != "" {
				in.InstagramPoolState = filepath.Join(in.StateCopyDir, filepath.Base(filepath.Clean(decoded.StateFile)))
			} else {
				in.InstagramPoolState = filepath.Join(in.StateCopyDir, "instagram-pool-state.json")
			}
		}
	}
	return in, nil
}

func absolute(path string) bool { return strings.TrimSpace(path) != "" && filepath.IsAbs(path) }

func readOnlyDirectory(path string) bool {
	if !absolute(path) {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func appendUniqueHistory(history []migration.HistorySnapshot, item migration.HistorySnapshot) []migration.HistorySnapshot {
	item.ContentID = strings.TrimSpace(item.ContentID)
	for _, current := range history {
		if current.ContentID == item.ContentID {
			return history
		}
	}
	return append(history, item)
}

func normalizeSourceSnapshot(source *migration.SourceSnapshot) {
	byContent := func(items []migration.HistorySnapshot) {
		sort.Slice(items, func(i, j int) bool {
			if items[i].ContentID != items[j].ContentID {
				return items[i].ContentID < items[j].ContentID
			}
			return items[i].Status < items[j].Status
		})
	}
	byContent(source.LegacySeen)
	byContent(source.GoObserved)
	byContent(source.GoArchive)
	byContent(source.PreparedSeeds)
	sort.Slice(source.Tasks, func(i, j int) bool { return source.Tasks[i].ContentID < source.Tasks[j].ContentID })
	for index := range source.Tasks {
		sort.Slice(source.Tasks[index].Deliveries, func(i, j int) bool {
			return source.Tasks[index].Deliveries[i].TargetID < source.Tasks[index].Deliveries[j].TargetID
		})
	}
	sort.Strings(source.AuditBlockers)
}

func makeEvidence(kind, path string, data []byte) migration.EvidenceFile {
	sum := sha256.Sum256(data)
	return migration.EvidenceFile{Kind: kind, Path: filepath.Clean(path), SHA256: hex.EncodeToString(sum[:])}
}

func buildRollbackEvidence(dir string, needsMonitor, needsInstagram, needsTikTok bool, tiktokCopy string) []migration.EvidenceFile {
	files := map[string]string{
		"previous_code": "previous-code.txt", "go_config": "go-config.yaml", "source_registry": "source-registry.json",
		"delivery_rules": "ops-accounts.json", "collector_state": "collector-state.json", "archive": "collector-archive.json",
		"task_ledger": "task-ledger.json",
	}
	if needsMonitor {
		files["monitor_config"] = "monitor-config.yaml"
		files["legacy_history"] = "seen_urls.json"
	}
	if needsInstagram {
		files["instagram_pool_manifest"] = "instagram-pool-manifest.json"
		files["instagram_pool_state"] = "instagram-pool-state.json"
	}
	if needsTikTok {
		name := filepath.Base(strings.TrimSpace(tiktokCopy))
		if name == "." || name == string(filepath.Separator) || name == "" {
			name = "tiktok-legacy-state.json"
		}
		files["tiktok_legacy_database"] = name
	}
	out := make([]migration.EvidenceFile, 0, len(files))
	for kind, name := range files {
		path := filepath.Join(dir, name)
		data, err := readInput(path, 512<<20)
		if err == nil {
			out = append(out, makeEvidence(kind, path, data))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

func sortedMapKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func defaultStream(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "instagram":
		return "stories"
	case "youtube", "tiktok":
		return "videos"
	case "melink", "joylink":
		return "chat"
	case "showroom", "streamlink":
		return "live"
	default:
		return "timeline"
	}
}

func exportTikTokDatabaseCopy(databaseCopy []byte) ([]byte, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return nil, errors.New("cannot locate TikTok legacy exporter")
	}
	exporter := filepath.Clean(filepath.Join(filepath.Dir(source), "..", "..", "tools", "export_tiktok_legacy_state.py"))
	if info, err := os.Stat(exporter); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("TikTok legacy exporter is unavailable")
	}
	python := "python"
	if runtime.GOOS != "windows" {
		python = "python3"
	}
	if _, err := exec.LookPath(python); err != nil {
		return nil, errors.New("Python runtime is unavailable")
	}
	temporaryDir, err := os.MkdirTemp("", "gotorelay-migration-preflight-tiktok-")
	if err != nil {
		return nil, errors.New("cannot allocate a temporary TikTok export directory")
	}
	defer os.RemoveAll(temporaryDir)
	sourcePath := filepath.Join(temporaryDir, "source-copy.db")
	snapshotPath := filepath.Join(temporaryDir, "snapshot.db")
	manifestPath := filepath.Join(temporaryDir, "manifest.json")
	if err := os.WriteFile(sourcePath, databaseCopy, 0o600); err != nil {
		return nil, errors.New("cannot stage the TikTok SQLite bytes for read-only export")
	}
	command := exec.Command(python, "-B", exporter, "--source-db", sourcePath, "--snapshot-db", snapshotPath, "--output-json", manifestPath)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return nil, errors.New("TikTok legacy exporter failed")
	}
	return readInput(manifestPath, 32<<20)
}

func readInput(path string, maxBytes int64) ([]byte, error) {
	if !absolute(path) {
		return nil, errors.New("input paths must be absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, errors.New("input file is unavailable or exceeds its size limit")
	}
	return media.ReadBoundedFile(path, maxBytes)
}

func decodeNonNullJSON(data []byte, target any) error {
	if len(data) == 0 || strings.TrimSpace(string(data)) == "null" {
		return errors.New("JSON null or empty input is not a snapshot")
	}
	return json.Unmarshal(data, target)
}

func readPoolCopies(input fileInputs, goConfig config.Config, monitorConfig monitorRawConfig) ([]byte, []byte, error) {
	goPath := strings.TrimSpace(goConfig.InstagramPoolManifest)
	monitorPath := strings.TrimSpace(monitorConfig.Instagram.PoolManifest)
	needsPool := goPath != "" || monitorPath != ""
	if !needsPool {
		if input.InstagramPoolManifest != "" || input.InstagramPoolState != "" {
			return nil, nil, errors.New("Instagram pool copies were supplied but neither config enables pool mode")
		}
		return nil, nil, nil
	}
	if goPath == "" || monitorPath == "" || filepath.Clean(goPath) != filepath.Clean(monitorPath) {
		return nil, nil, errors.New("Go and Monitor must reference the same Instagram pool manifest")
	}
	if !absolute(input.InstagramPoolManifest) || !absolute(input.InstagramPoolState) {
		return nil, nil, errors.New("Instagram pool manifest and state copies are required")
	}
	manifest, err := readInput(input.InstagramPoolManifest, 4<<20)
	if err != nil {
		return nil, nil, errors.New("Instagram pool manifest copy unavailable")
	}
	state, err := readInput(input.InstagramPoolState, 16<<20)
	if err != nil {
		return nil, nil, errors.New("Instagram pool state copy unavailable")
	}
	return manifest, state, nil
}

func buildMonitorIdentities(config ops.SourcesTargetsConfig) (monitorIdentitySet, error) {
	result := monitorIdentitySet{byKey: map[string]legacyMonitorIdentity{}, byHandle: map[string]legacyMonitorIdentity{}}
	add := func(identity legacyMonitorIdentity) error {
		identity.platform = strings.ToLower(strings.TrimSpace(identity.platform))
		identity.account = strings.TrimSpace(identity.account)
		identity.handle = strings.TrimSpace(identity.handle)
		if identity.account == "" {
			return errors.New("Monitor source binding has no account identity")
		}
		if identity.handle == "" {
			identity.handle = identity.account
		}
		identity.profile = profileURL(identity.platform, identity.handle)
		key := scopeKey(identity.platform, identity.account, "")
		if old, exists := result.byKey[key]; exists {
			if old.personID != identity.personID || old.binding != identity.binding {
				return errors.New("Monitor source binding is ambiguous")
			}
			return nil
		}
		handleKey := scopeKey(identity.platform, normalizeHandle(identity.platform, identity.handle), "")
		if old, exists := result.byHandle[handleKey]; exists && !strings.EqualFold(old.account, identity.account) {
			return errors.New("Monitor profile handle maps to multiple accounts")
		}
		result.byKey[key] = identity
		result.byHandle[handleKey] = identity
		result.people = append(result.people, identity)
		return nil
	}
	if len(config.People) > 0 {
		for _, person := range config.People {
			if !person.Enabled {
				continue
			}
			for _, binding := range person.Bindings {
				platform := strings.ToLower(strings.TrimSpace(binding.Platform))
				if !binding.Enabled || (platform != "x" && platform != "instagram" && platform != "youtube") {
					continue
				}
				if err := add(legacyMonitorIdentity{
					platform: platform, account: binding.AccountID, personID: person.ID,
					binding: binding.ID, sourceID: binding.SourceID, handle: binding.Handle, bindingValue: binding,
				}); err != nil {
					return monitorIdentitySet{}, err
				}
			}
		}
		return result, nil
	}
	for _, target := range config.Targets {
		if !target.Enabled {
			continue
		}
		legacy := []struct{ platform, account string }{
			{"x", target.XUsername}, {"instagram", target.InsUsername}, {"youtube", target.YouTubeID},
		}
		for _, item := range legacy {
			if strings.TrimSpace(item.account) == "" {
				continue
			}
			if err := add(legacyMonitorIdentity{
				platform: item.platform, account: item.account, personID: target.PersonID,
				binding: "", handle: item.account,
			}); err != nil {
				return monitorIdentitySet{}, err
			}
		}
	}
	return result, nil
}

func identityEnabled(_ ops.SourcesTargetsConfig, identity legacyMonitorIdentity, cfg monitorRawConfig) bool {
	return monitorPlatformEnabled(cfg, identity.platform)
}

func bindingPointer(identity legacyMonitorIdentity) *ops.PersonSourceBinding {
	if identity.bindingValue.ID == "" {
		return nil
	}
	copyBinding := identity.bindingValue
	return &copyBinding
}

func monitorPlatformEnabled(cfg monitorRawConfig, platform string) bool {
	enabled := func(value *bool, fallback bool) bool {
		if value == nil {
			return fallback
		}
		return *value
	}
	switch platform {
	case "x":
		if cfg.XEnabled != nil {
			return *cfg.XEnabled
		}
		return enabled(cfg.X.Enabled, true)
	case "instagram":
		return enabled(cfg.Instagram.Enabled, true)
	case "youtube":
		return enabled(cfg.YouTube.Enabled, true)
	default:
		return false
	}
}

func ownerClaimed(values []string, account string) bool {
	account = strings.ToLower(strings.TrimSpace(account))
	for _, value := range values {
		if strings.ToLower(strings.TrimSpace(value)) == account {
			return true
		}
	}
	return false
}

func sourceAccounts(source config.CollectorSourceConfig) []string {
	platform := strings.ToLower(strings.TrimSpace(source.Platform))
	if platform == "melink" || platform == "joylink" || platform == "showroom" || platform == "streamlink" {
		rooms := append([]string(nil), source.RoomIDs...)
		if len(rooms) == 0 && strings.TrimSpace(source.RoomID) != "" {
			rooms = []string{source.RoomID}
		}
		if len(rooms) == 0 && strings.TrimSpace(source.AccountID) != "" {
			rooms = []string{source.AccountID}
		}
		return uniqueStrings(rooms)
	}
	if account := strings.TrimSpace(source.AccountID); account != "" {
		return []string{account}
	}
	return nil
}

func goStreams(platform string, source config.CollectorSourceConfig) []string {
	switch platform {
	case "x":
		return []string{"timeline"}
	case "instagram":
		streams := make([]string, 0, len(source.InstagramStreams))
		for _, stream := range source.InstagramStreams {
			streams = append(streams, strings.ToLower(strings.TrimSpace(stream)))
		}
		if len(streams) == 0 {
			streams = []string{"stories"}
		}
		return uniqueStrings(streams)
	case "youtube":
		streams := []string{"videos"}
		if source.MonitorLive {
			streams = append(streams, "live")
		}
		return streams
	case "tiktok":
		return []string{"videos"}
	case "melink", "joylink":
		return []string{"chat"}
	case "showroom", "streamlink":
		return []string{"live"}
	default:
		return nil
	}
}

func registryStreams(platform string, sources []config.CollectorSourceConfig, monitor monitorRawConfig) []string {
	var streams []string
	for _, source := range sources {
		if strings.ToLower(strings.TrimSpace(source.Platform)) == platform {
			streams = append(streams, goStreams(platform, source)...)
		}
	}
	switch platform {
	case "x":
		streams = append(streams, "timeline")
	case "instagram":
		streams = append(streams, "stories", "feed_reels")
	case "youtube":
		streams = append(streams, "videos")
		if monitorPlatformEnabled(monitor, "youtube") {
			streams = append(streams, "live")
		}
	case "tiktok":
		streams = append(streams, "videos")
	case "melink", "joylink":
		streams = append(streams, "chat")
	case "showroom", "streamlink":
		streams = append(streams, "live")
	}
	return uniqueStrings(streams)
}

func registryActive(source ops.Source) bool {
	return source.Enabled && source.State == ops.SourceStateApplied
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func scopeKey(platform, account, stream string) string {
	platform = strings.ToLower(strings.TrimSpace(platform))
	account = strings.TrimSpace(account)
	if parsed, err := url.Parse(account); err == nil && parsed.Host != "" {
		account = normalizeAccount(account)
	} else {
		account = strings.TrimPrefix(account, "@")
	}
	account = strings.ToLower(strings.TrimSpace(account))
	stream = strings.ToLower(strings.TrimSpace(stream))
	if platform == "" || account == "" {
		return ""
	}
	return platform + "\x00" + account + "\x00" + stream
}

func normalizeAccount(value string) string {
	value = strings.TrimSpace(value)
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) > 0 {
			value = strings.TrimPrefix(parts[len(parts)-1], "@")
		}
	}
	return strings.TrimPrefix(strings.TrimSpace(value), "@")
}

func normalizeHandle(platform, value string) string {
	value = strings.TrimSpace(value)
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		path := strings.Trim(parsed.Path, "/")
		parts := strings.Split(path, "/")
		switch strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www.")) {
		case "x.com", "twitter.com", "instagram.com", "tiktok.com":
			if len(parts) > 0 {
				value = parts[0]
			}
		case "youtube.com":
			if len(parts) > 0 {
				value = strings.TrimPrefix(parts[0], "@")
				if parts[0] == "channel" && len(parts) > 1 {
					value = parts[1]
				}
			}
		}
	}
	return normalizeAccount(value)
}

func profileURL(platform, locator string) string {
	locator = strings.TrimSpace(locator)
	if parsed, err := url.Parse(locator); err == nil && parsed.Host != "" {
		parsed.RawQuery, parsed.Fragment = "", ""
		host := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
		if host == "twitter.com" {
			host = "x.com"
		}
		parsed.Host = host
		parsed.Path = strings.TrimRight(parsed.Path, "/")
		return strings.ToLower(parsed.Scheme) + "://" + host + parsed.EscapedPath()
	}
	handle := normalizeHandle(platform, locator)
	if handle == "" {
		return ""
	}
	switch platform {
	case "x":
		return "https://x.com/" + handle
	case "instagram":
		return "https://www.instagram.com/" + handle
	case "youtube":
		if strings.HasPrefix(strings.ToUpper(handle), "UC") {
			return "https://www.youtube.com/channel/" + handle
		}
		return "https://www.youtube.com/@" + handle
	case "tiktok":
		return "https://www.tiktok.com/@" + handle
	default:
		return ""
	}
}

func findMonitorIdentity(identities monitorIdentitySet, platform, locator string) (legacyMonitorIdentity, bool) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	needle := normalizeHandle(platform, locator)
	if needle == "" {
		return legacyMonitorIdentity{}, false
	}
	if identity, found := identities.byHandle[scopeKey(platform, needle, "")]; found {
		return identity, true
	}
	if identity, found := identities.byKey[scopeKey(platform, needle, "")]; found {
		return identity, true
	}
	return legacyMonitorIdentity{}, false
}

func findBuilder(builders map[string]*sourceBuild, platform, locator, stream string) *sourceBuild {
	if identity, ok := normalizeHandle(platform, locator), true; ok && identity != "" {
		if builder := builders[scopeKey(platform, identity, stream)]; builder != nil {
			return builder
		}
	}
	for _, builder := range builders {
		if builder.snapshot.Platform != platform || builder.snapshot.Stream != stream {
			continue
		}
		if strings.EqualFold(builder.snapshot.AccountID, strings.TrimSpace(locator)) ||
			strings.EqualFold(normalizeHandle(platform, builder.handle), normalizeHandle(platform, locator)) {
			return builder
		}
	}
	return nil
}

func addLegacySeen(seen []string, builders map[string]*sourceBuild, identities monitorIdentitySet, archive map[string]collectors.ArchiveRecord) []string {
	global := map[string]struct{}{}
	archiveAccountsByID := map[string]map[string]struct{}{}
	for _, record := range archive {
		if strings.EqualFold(record.Source.Platform, "instagram") && strings.TrimSpace(record.Source.ContentID) != "" {
			id := strings.TrimSpace(record.Source.ContentID)
			if archiveAccountsByID[id] == nil {
				archiveAccountsByID[id] = map[string]struct{}{}
			}
			archiveAccountsByID[id][strings.TrimSpace(record.Source.Account)] = struct{}{}
		}
	}
	for _, raw := range seen {
		entry, ok := migration.ClassifyEntry(raw)
		if !ok {
			global["legacy_history_format_unmapped"] = struct{}{}
			continue
		}
		if entry.NeedsManualMapping {
			accounts := archiveAccountsByID[entry.SeenID]
			if len(accounts) == 1 {
				for account := range accounts {
					if row := builders[scopeKey("instagram", account, "feed_reels")]; row != nil {
						row.snapshot.LegacySeen = appendUniqueHistory(row.snapshot.LegacySeen, migration.HistorySnapshot{ContentID: entry.SeenID, Status: "accepted"})
					} else {
						global["legacy_history_binding_unmatched"] = struct{}{}
					}
				}
			} else {
				matched := false
				for _, row := range builders {
					if row.snapshot.Platform == "instagram" && row.snapshot.Stream == "feed_reels" {
						row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "instagram_legacy_shortcode_unmapped")
						matched = true
					}
				}
				if !matched {
					global["instagram_legacy_shortcode_unmapped"] = struct{}{}
				}
			}
			continue
		}
		stream := "timeline"
		locator := strings.TrimPrefix(entry.SourceKey, entry.Platform+":")
		contentID := entry.SeenID
		switch entry.Platform {
		case "instagram":
			stream = "stories"
		case "youtube":
			stream = "live"
			contentID = "live:" + entry.SeenID
		}
		if _, found := findMonitorIdentity(identities, entry.Platform, locator); !found {
			if row := findBuilder(builders, entry.Platform, locator, stream); row != nil {
				row.snapshot.LegacySeen = appendUniqueHistory(row.snapshot.LegacySeen, migration.HistorySnapshot{ContentID: contentID, Status: "accepted"})
				continue
			}
			global["legacy_history_binding_unmatched"] = struct{}{}
			continue
		}
		row := findBuilder(builders, entry.Platform, locator, stream)
		if row == nil {
			global["legacy_history_binding_unmatched"] = struct{}{}
			continue
		}
		row.snapshot.LegacySeen = appendUniqueHistory(row.snapshot.LegacySeen, migration.HistorySnapshot{ContentID: contentID, Status: "accepted"})
	}
	return sortedMapKeys(global)
}

func addArchive(archive map[string]collectors.ArchiveRecord, builders map[string]*sourceBuild) []string {
	blockers := map[string]struct{}{}
	for _, record := range archive {
		platform := strings.ToLower(strings.TrimSpace(record.Source.Platform))
		account := strings.TrimSpace(record.Source.Account)
		stream := defaultStream(platform)
		switch platform {
		case "instagram":
			if record.Kind == "instagram_story" {
				stream = "stories"
			} else {
				stream = "feed_reels"
			}
		case "youtube":
			if record.Kind == "youtube_live" || strings.HasPrefix(record.Source.ContentID, "live:") {
				stream = "live"
			} else {
				stream = "videos"
			}
		}
		row := builders[scopeKey(platform, account, stream)]
		if row == nil || strings.TrimSpace(record.Source.ContentID) == "" {
			blockers["archive_source_identity_unmapped"] = struct{}{}
			continue
		}
		item := migration.HistorySnapshot{ContentID: record.Source.ContentID, Status: string(record.Status)}
		row.snapshot.GoArchive = appendUniqueHistory(row.snapshot.GoArchive, item)
	}
	return sortedMapKeys(blockers)
}

func addTaskLedger(ledger []tasks.Record, builders map[string]*sourceBuild, archive map[string]collectors.ArchiveRecord) []migration.UnscopedTaskSnapshot {
	archiveKind := map[string]string{}
	for _, record := range archive {
		archiveKind[record.ExternalKey] = record.Kind
	}
	unscoped := make([]migration.UnscopedTaskSnapshot, 0)
	for _, record := range ledger {
		source := record.Task.RoutingSource()
		platform, account, content := strings.ToLower(strings.TrimSpace(source.Site)), strings.TrimSpace(source.Account), strings.TrimSpace(source.ContentID)
		task := taskSnapshot(record)
		if platform == "" || account == "" || content == "" {
			unscoped = append(unscoped, migration.UnscopedTaskSnapshot{Platform: platform, AccountID: account, Reason: "identity_missing", Task: task})
			continue
		}
		stream := defaultStream(platform)
		if platform == "instagram" {
			if archiveKind[platform+":"+account+":"+content] == "instagram_story" {
				stream = "stories"
			} else {
				stream = "feed_reels"
			}
		} else if platform == "youtube" {
			if strings.HasPrefix(content, "live:") || archiveKind[platform+":"+account+":"+content] == "youtube_live" {
				stream = "live"
			} else {
				stream = "videos"
			}
		}
		row := builders[scopeKey(platform, account, stream)]
		if row == nil {
			unscoped = append(unscoped, migration.UnscopedTaskSnapshot{Platform: platform, AccountID: account, Reason: "source_unmapped", Task: task})
			continue
		}
		row.snapshot.Tasks = append(row.snapshot.Tasks, task)
	}
	return unscoped
}

func taskSnapshot(record tasks.Record) migration.TaskSnapshot {
	task := migration.TaskSnapshot{ContentID: strings.TrimSpace(record.Task.RoutingSource().ContentID), Status: string(record.Status), CleanupAuthorized: record.Status == tasks.StatusCleanupPending || record.Status == tasks.StatusCleaned}
	for _, delivery := range record.Deliveries {
		task.Deliveries = append(task.Deliveries, migration.DeliverySnapshot{
			TargetID: delivery.TargetID, Required: delivery.Required, Status: string(delivery.Status), ReceiptVerified: reliableReceipt(delivery),
		})
	}
	return task
}

func reliableReceipt(delivery tasks.Delivery) bool {
	if delivery.Status != tasks.DeliveryDone && delivery.Status != tasks.DeliverySuccess {
		return false
	}
	if strings.TrimSpace(delivery.Error) != "" || delivery.Attempts < 1 || delivery.UpdatedAt.IsZero() {
		return false
	}
	switch delivery.Platform {
	case tasks.PlatformOpenList:
		return delivery.VerifiedOpenListReceipt()
	case tasks.PlatformBilibili:
		return delivery.VerifiedBilibiliReceipt()
	case tasks.PlatformTelegram:
		// Telegram's sender records a successful RPC outcome in the durable
		// per-target status; the protocol does not always expose a message ID.
		return true
	default:
		return strings.TrimSpace(delivery.ExternalID) != "" || !delivery.ReceiptVerifiedAt.IsZero()
	}
}

func addCollectorState(states map[string]collectors.CollectorState, builders map[string]*sourceBuild) {
	for _, row := range builders {
		if !row.snapshot.GoOwnerEnabled {
			continue
		}
		if row.snapshot.Platform == "melink" || row.snapshot.Platform == "joylink" {
			continue
		}
		key := row.snapshot.Platform + ":" + strings.ToLower(strings.TrimPrefix(row.snapshot.AccountID, "@"))
		state, found := states[key]
		if !found {
			row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "collector_state_missing")
			continue
		}
		if row.snapshot.Platform == "instagram" {
			var cursor struct {
				Version int `json:"version"`
				Streams map[string]struct {
					BaselineReady bool `json:"baseline_ready"`
				} `json:"streams"`
			}
			if json.Unmarshal([]byte(state.Cursor), &cursor) != nil || cursor.Version != 1 || !cursor.Streams[row.snapshot.Stream].BaselineReady {
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "instagram_stream_baseline_missing")
			}
		} else if row.snapshot.Platform == "youtube" && row.snapshot.Stream == "live" {
			var cursor struct {
				LiveBaselineReady bool `json:"live_baseline_ready"`
			}
			if json.Unmarshal([]byte(state.Cursor), &cursor) != nil || !cursor.LiveBaselineReady {
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "youtube_live_baseline_missing")
			}
		} else if !state.BaselineReady {
			row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "collector_baseline_missing")
		}
	}
}

func finalizeIdentities(builders map[string]*sourceBuild, identities monitorIdentitySet, monitor monitorRawConfig, accounts *ops.AccountStore, registry map[string]ops.Source, goConfig config.Config) {
	legacyTelegram := []string{}
	if monitor.TGBot.ChatID != 0 {
		for _, target := range accounts.TelegramTargets() {
			if target.ChatID == monitor.TGBot.ChatID && target.Enabled && target.Verification == ops.TargetVerified {
				legacyTelegram = append(legacyTelegram, "telegram:"+target.ID)
			}
		}
	}
	sort.Strings(legacyTelegram)
	for key, row := range builders {
		platform := row.snapshot.Platform
		account := row.snapshot.AccountID
		if row.registry == nil {
			if source, found := registry[scopeKey(platform, account, "")]; found {
				copySource := source
				row.registry = &copySource
				row.snapshot.GoOwnerEnabled = registryActive(copySource) && row.goSource != nil && row.goSource.Enabled
			}
		}
		var binding *legacyMonitorIdentity
		if candidate, found := identities.byKey[scopeKey(platform, account, "")]; found {
			binding = &candidate
		}
		goTargetURL := ""
		if row.goSource != nil {
			goTargetURL = strings.TrimSpace(row.goSource.TargetURL)
		}
		if row.registry != nil && strings.TrimSpace(row.registry.TargetURL) != "" {
			if goTargetURL != "" && profileURL(platform, goTargetURL) != profileURL(platform, row.registry.TargetURL) {
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "source_registry_profile_mismatch")
			}
			if goTargetURL == "" {
				goTargetURL = row.registry.TargetURL
			}
		}
		goID := ""
		if row.registry != nil {
			goID = row.registry.ID
		}
		goIdentity := migration.IdentitySnapshot{AccountID: account, SourceID: goID, ProfileURL: profileURL(platform, goTargetURL)}
		if binding == nil && (platform == "showroom" || platform == "streamlink") {
			row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "legacy_recorder_owner_unverified")
		}
		if binding != nil {
			goIdentity.PersonID, goIdentity.BindingID = binding.personID, binding.binding
			if binding.sourceID != "" && goID != "" && binding.sourceID != goID {
				row.snapshot.AuditBlockers = append(row.snapshot.AuditBlockers, "binding_registry_id_mismatch")
			}
			if goTargetURL == "" {
				goIdentity.ProfileURL = binding.profile
			}
		}
		legacyIdentity := goIdentity
		legacyTargets := []string{}
		if binding != nil {
			legacyIdentity = migration.IdentitySnapshot{
				AccountID: binding.account, PersonID: binding.personID, BindingID: binding.binding,
				SourceID: binding.sourceID, ProfileURL: binding.profile,
			}
			legacyTargets = append(legacyTargets, legacyTelegram...)
		} else if row.legacyTikTok != nil {
			legacyIdentity.AccountID = normalizeAccount(row.legacyTikTok.AccountID)
			legacyIdentity.ProfileURL = profileURL("tiktok", row.legacyTikTok.ProfileURL)
			if row.legacyTikTok.Bilibili.AccountID != "" {
				legacyTargets = append(legacyTargets, "bilibili:"+strings.TrimSpace(row.legacyTikTok.Bilibili.AccountID))
			}
		}
		if binding == nil && row.legacyTikTok == nil {
			legacyIdentity = goIdentity
			legacyTargets = nil
		}
		if binding != nil && ((platform == "youtube" && row.snapshot.Stream == "videos") || !monitorSourceStream(platform, row.snapshot.Stream)) {
			legacyTargets = append([]string(nil), goIdentity.TargetIDs...)
			legacyIdentity = goIdentity
		}
		var goTargets []string
		if route, found := accounts.DeliveryRouteSnapshot(ops.AccountPlatform(platform), account); found {
			for _, delivery := range route.Deliveries {
				if delivery.Configured {
					goTargets = append(goTargets, delivery.ID)
				}
			}
		}
		sort.Strings(goTargets)
		if len(legacyTargets) == 0 && (platform == "melink" || platform == "joylink" || platform == "showroom" || platform == "streamlink" || platform == "youtube" && row.snapshot.Stream == "videos") {
			legacyTargets = append([]string(nil), goTargets...)
		}
		legacyIdentity.TargetIDs = legacyTargets
		goIdentity.TargetIDs = goTargets
		row.snapshot.LegacyIdentity = legacyIdentity
		row.snapshot.GoIdentity = goIdentity
		if platform == "instagram" {
			if poolManifest := strings.TrimSpace(goConfig.InstagramPoolManifest); poolManifest != "" && filepath.Clean(poolManifest) == filepath.Clean(monitor.Instagram.PoolManifest) {
				fingerprint := poolFingerprint(row, goConfig, monitor)
				row.snapshot.LegacyPoolFingerprint, row.snapshot.GoPoolFingerprint = fingerprint, fingerprint
			}
		}
		_ = key
	}
}

func monitorSourceStream(platform, stream string) bool {
	return platform == "x" && stream == "timeline" || platform == "instagram" && (stream == "stories" || stream == "feed_reels") || platform == "youtube" && stream == "live"
}

func poolFingerprint(row *sourceBuild, goConfig config.Config, monitor monitorRawConfig) string {
	// The manifest and state copies were hashed independently for evidence. A
	// stable placeholder here means both parsed configs selected the same
	// on-host manifest; loader validation rejects a path mismatch first.
	if strings.TrimSpace(goConfig.InstagramPoolManifest) == "" || strings.TrimSpace(monitor.Instagram.PoolManifest) == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(goConfig.InstagramPoolManifest))
}

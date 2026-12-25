package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	collectors "gotobot/internal/collector"
	collectorbootstrap "gotobot/internal/collector/bootstrap"
	"gotobot/internal/collector/instagram"
	"gotobot/internal/collector/melink"
	"gotobot/internal/collector/showroom"
	"gotobot/internal/config"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/delivery/notification"
	"gotobot/internal/delivery/qqlink"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/media"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/scheduler/worker"
	"gotobot/internal/security"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/security/credentials"
	"gotobot/internal/server"
	"gotobot/internal/server/api"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpapi"
	"gotobot/internal/server/ops"
	"gotobot/internal/store"
	"gotobot/internal/store/datadir"
	"gotobot/internal/store/state"
)

// dashboardTelegramTargetVerifier keeps target activation tied to the same
// MTProto account that will later deliver historical replay media.
type dashboardTelegramTargetVerifier struct{ client *telegram.Client }

func (v dashboardTelegramTargetVerifier) VerifyTelegramTarget(ctx context.Context, target ops.TelegramTarget) error {
	if v.client == nil {
		return fmt.Errorf("telegram client is unavailable")
	}
	return v.client.SendMTProtoText(ctx, ops.TelegramChannelTarget(target), "GotoBot 频道验证成功：此频道可接收监控与历史补发。")
}

func main() {
	configureMemoryBudget()
	configPath := flag.String("config", "", "path to config file (default: <data-dir>/config/config.yaml, or a legacy config.yaml beside the program)")
	dataDirFlag := flag.String("data-dir", "", "unified runtime data directory (overrides GOTORELAY_DATA_DIR)")
	refreshReplaySource := flag.String("refresh-replay-source", "", "one configured replay source key to refresh from source history")
	refreshReplayRoom := flag.String("refresh-replay-room", "", "one replay room ID to refresh from source history")
	flag.Parse()

	resolution, err := resolveDataDirectory(*configPath, *dataDirFlag)
	if err != nil {
		log.Fatalf("resolve data directory: %v", err)
	}
	cfg, err := config.LoadWithOptions(resolution.ConfigPath, config.LoadOptions{
		DataDir:    resolution.Layout.Root,
		Legacy:     resolution.Legacy,
		LegacyRoot: resolution.LegacyRoot,
	})
	if err != nil {
		log.Fatalf("load config: %v (data directory %s; run gotorelay-data init or pass -config)", err, resolution.Layout.Root)
	}
	if err := cfg.ValidateStartup(); err != nil {
		log.Fatalf("invalid config: %v", err)
	}
	log.Printf("data directory: root=%s source=%s legacy=%t config=%s", resolution.Layout.Root, resolution.Source, resolution.Legacy, resolution.ConfigPath)
	for _, warning := range resolution.Warnings {
		log.Printf("data directory warning: %s", warning)
	}
	if !resolution.Legacy {
		if err := resolution.Layout.Ensure(); err != nil {
			log.Fatalf("prepare data directory: %v", err)
		}
	}

	if err := ensureDirs(cfg); err != nil {
		log.Fatalf("prepare directories: %v", err)
	}
	runtimeStore, err := openRuntimeStore(cfg)
	if err != nil {
		log.Fatalf("initialize durable SQLite state: %v", err)
	}
	defer func() {
		if err := runtimeStore.Close(); err != nil {
			log.Printf("close SQLite runtime store: %v", err)
		}
	}()

	whitelistStore, err := state.NewWhitelistStore(whitelistStatePath(cfg), cfg.AdminIDs)
	if err != nil {
		log.Fatalf("init whitelist store: %v", err)
	}

	recentStore, err := tasks.NewRecentStore(recentTasksStatePath(cfg), cfg.MaxRecentTasks)
	if err != nil {
		log.Fatalf("init recent task store: %v", err)
	}
	taskLedger, dispatcher, queueBackend, err := newTaskRuntime(cfg, runtimeStore)
	if err != nil {
		log.Fatalf("init SQLite task runtime: %v", err)
	}
	priorities, err := tasks.LoadTransferPriorities(cfg.TransferPriorityFile)
	if err != nil {
		log.Printf("Transfer priorities unavailable; using existing order: %v", err)
		priorities = tasks.TransferPriorities{}
	}
	requeued, blocked, err := taskLedger.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		log.Fatalf("recover durable queue state: %v", err)
	}
	if requeued > 0 || blocked > 0 {
		log.Printf("queue recovery: requeued=%d blocked_uncertain=%d", requeued, blocked)
	}

	runtimeCfgStore, err := state.NewRuntimeConfigStore(runtimeConfigStatePath(cfg), cfg)
	if err != nil {
		log.Fatalf("init runtime config store: %v", err)
	}
	opsStore, err := ops.NewStore(cfg.OpsEventsFile, cfg.OpsMaxEvents)
	if err != nil {
		log.Fatalf("init ops event store: %v", err)
	}
	opsManager, err := ops.NewManager(cfg.OpsTargetsFile, cfg.OpsRoutesFile, cfg.OpsAuditFile)
	if err != nil {
		log.Fatalf("init ops manager: %v", err)
	}
	if err := opsManager.SetRouteAuthority(cfg.RouteAuthority); err != nil {
		log.Fatalf("configure route authority: %v", err)
	}
	p3Config, err := ops.NewP3ConfigStore(cfg.P3ConfigFile)
	if err != nil {
		log.Fatalf("init p3 config store: %v", err)
	}
	accountStore, err := ops.NewSQLiteAccountStore(runtimeStore, cfg.OpsCredentialsDir)
	if err != nil {
		log.Fatalf("init account settings store: %v", err)
	}

	taskQueue := queue.New(cfg.QueueCapacity)
	downloader := download.New(cfg)
	var poolRunner instagram.InstagramPoolRunner
	if cfg.InstagramPoolManifest != "" {
		pool, err := download.NewInstagramPoolRuntime(runtimeStore, cfg.InstagramPoolManifest)
		if err != nil {
			log.Fatalf("init Instagram pool: %v", err)
		}
		if err = downloader.SetInstagramPoolRuntime(pool); err != nil {
			log.Fatal(err)
		}
		poolRunner = pool
	}
	if err := downloader.InitializeMCPScopedMedia(context.Background()); err != nil {
		log.Fatalf("MCP scoped media startup probe: %v", err)
	}
	commandHandler := telegram.NewHandler(
		cfg,
		taskQueue,
		security.New(whitelistStore),
		whitelistStore,
		recentStore,
		taskLedger,
		runtimeCfgStore,
		nil,
	)
	commandHandler.SetPlanner(opsManager)
	commandHandler.SetSubmitter(dispatcher)

	mtprotoClient := telegram.NewClientWithPeerCache(cfg, commandHandler, runtimeStore)
	commandHandler.SetResolver(mtprotoClient)
	commandHandler.SetNotifier(mtprotoClient)
	commandHandler.SetReactor(mtprotoClient)
	taskWorker := worker.New(taskQueue, downloader, mtprotoClient, recentStore, taskLedger, cfg.ProtectContent, cfg.FFmpegPath, cfg.MaxUploadSizeMB, cfg.MaxDownloadRetries, cfg.RetryDelay)
	taskWorker.SetUploadPriority(priorities.Upload)
	var notificationPeople *ops.SourcesTargetsStore
	if cfg.IdolMonitorConfigFile != "" {
		if people, peopleErr := ops.NewSourcesTargetsStore(cfg.IdolMonitorConfigFile); peopleErr != nil {
			log.Printf("notification person bindings unavailable: %v", peopleErr)
		} else {
			notificationPeople = people
			taskWorker.SetPersonResolver(people.PersonDisplayNameForSource)
		}
	}
	taskWorker.SetFFprobePath(cfg.FFprobePath)
	taskWorker.SetScheduler(dispatcher)
	taskWorker.SetFailedArtifactRetention(cfg.FailedArtifactRetention)
	notificationDispatcher := notification.NewDispatcher(accountStore, mtprotoClient)
	defer notificationDispatcher.Close()
	notificationDispatcher.SetMinInterval(cfg.NotificationMinInterval)
	if err := notificationDispatcher.SetAlertPolicy(filepath.Join(cfg.StateDir, "notification-alerts.json"), cfg.NotificationAlertCooldown); err != nil {
		log.Printf("notification alert state unavailable: %v", err)
	}
	taskWorker.SetEventDispatcher(notificationDispatcher)
	taskWorker.SetDiskNotice(notificationDispatcher.DispatchDiskWarning)
	taskWorker.SetFixedDeliveryObserver(func(roomKey string, platform tasks.Platform, accountID string, succeeded bool, at time.Time) error {
		return accountStore.RecordObservedDelivery(roomKey, ops.AccountPlatform(platform), accountID, succeeded, at)
	})
	credentialResolver, err := credentials.New(credentials.Config{
		CredentialDir: cfg.OpsCredentialsDir,
		AllowedRoots:  []string{cfg.OpsCredentialsDir, cfg.BiliupAccountDir, cfg.AcfunAccountDir},
		SOPSPath:      cfg.SOPSPath,
		TempDir:       cfg.TempDir,
		Timeout:       cfg.CredentialResolveTimeout,
		MaxBytes:      cfg.CredentialMaxBytes,
	})
	if err != nil {
		log.Fatalf("init credential resolver: %v", err)
	}
	accountCredentials := credentials.AccountMaterializer{Store: accountStore, Resolver: credentialResolver}
	uploadRegistry := deliveryruntime.NewRegistry()
	biliupUploader := deliveryruntime.NewBiliupUploaderWithTimeout(cfg.BiliupPath, cfg.BiliupAccountDir, cfg.BiliupDefaultTID, cfg.DeliveryCommandTimeout)
	biliupUploader.CooldownStatePath = filepath.Join(cfg.StateDir, "bilibili_cooldown.json")
	biliupUploader.SetCredentialResolver(accountCredentials)
	uploadRegistry.Register(tasks.PlatformBilibili, biliupUploader)
	// The native uploader uses the same explicitly selected account credential
	// materializer as the previous Go wrapper. Never silently switch to a
	// different account from the legacy Y2A cookie directory.
	acfunUploader := deliveryruntime.NewNativeAcfunUploader(cfg.AcfunAccountDir, cfg.AcfunDefaultChannel, cfg.DeliveryCommandTimeout)
	acfunUploader.SetCredentialResolver(accountCredentials)
	uploadRegistry.Register(tasks.PlatformAcfun, acfunUploader)
	openListUploader := deliveryruntime.NewOpenListUploader(cfg.OpsCredentialsDir, accountCredentials)
	openListTargets := openListTargetSyncer{store: accountStore, uploader: openListUploader}
	openListTargets.Refresh()
	uploadRegistry.Register(tasks.PlatformOpenList, openListUploader)
	commandHandler.SetOpenListLinkResolver(openListUploader)
	// Legacy Y2A may select credentials from an unrelated cookie directory.
	// Require an explicit credential migration rather than silently rerouting.
	if cfg.Y2AAcfunEnabled {
		log.Fatal("legacy Y2A AcFun is no longer a runtime uploader; migrate the selected account credential and disable y2a_acfun_enabled before starting")
	}
	taskWorker.SetUploadRegistry(uploadRegistry)

	dashboard := ops.NewDashboard(opsStore, cfg.OpsEventToken)
	dashboard.SetMCPPriorityPath(cfg.TransferPriorityFile)
	if cfg.PythonMonitorControlEnabled {
		pyControl, controlErr := ops.NewPythonMonitorControl(ops.PythonMonitorControlConfig{Enabled: true, Directory: cfg.PythonMonitorControlDir, Owner: cfg.PythonMonitorControlOwner, HMACKey: cfg.PythonMonitorControlKey, RequestTTL: cfg.PythonMonitorRequestTTL, HeartbeatTTL: cfg.PythonMonitorHeartbeatTTL, ResultWait: cfg.PythonMonitorResultWait})
		if controlErr != nil {
			log.Fatalf("Python owner control initialization failed")
		}
		dashboard.SetMCPPythonControl(pyControl)
	}
	qqSettings, qqSettingsErr := ops.NewQQLinkSettingsStore(
		filepath.Join(cfg.StateDir, "qq-link", "config.json"), len(cfg.CollectorSources) > 0,
	)
	if qqSettingsErr != nil {
		log.Printf("QQ LINK settings panel unavailable")
	} else {
		dashboard.SetQQLinkSettingsStore(qqSettings)
	}
	if registry, regErr := ops.OpenSourceRegistry(cfg.SourceRegistryFile, ops.RegistryOptions{}); regErr != nil {
		log.Printf("source registry unavailable: %v", regErr)
	} else {
		dashboard.SetSourceRegistry(registry)
	}
	if planner, plannerErr := ops.NewSourceApplyPlanner(cfg.SourceApplyPlansFile); plannerErr != nil {
		log.Printf("source apply planner unavailable: %v", plannerErr)
	} else {
		dashboard.SetSourceApplyPlanner(planner)
	}
	// ops_password_hash (argon2id/bcrypt) wins over the deprecated
	// ops_password_sha256; SetLoginCredentials reports a legacy value once.
	dashboard.SetLoginCredentials(cfg.OpsUsername, cfg.OpsPasswordCredential())
	if err := dashboard.SetTrustedProxies(cfg.OpsTrustedProxyIPs); err != nil {
		log.Fatalf("invalid ops_trusted_proxy_ips: %v", err)
	}
	if cfg.ShowroomDashboardFile != "" {
		showroomReader := ops.NewShowroomReader(cfg.ShowroomDashboardFile, time.Now)
		showroomReader.SetRoomNames(cfg.ShowroomRoomNames)
		dashboard.SetShowroomReader(showroomReader)
	}
	if cfg.ShowroomDeliveryFile != "" {
		dashboard.SetShowroomDeliveryReader(ops.NewShowroomDeliveryReader(cfg.ShowroomDeliveryFile, time.Now))
	}
	dashboard.SetAdmin(opsManager, taskLedger, taskWorker)
	dashboard.SetTaskCanceler(taskWorker)
	dashboard.SetTaskOpenListReconciler(taskWorker)
	dashboard.SetOpenListTargetRefresher(openListTargets)
	dashboard.SetDiskProbePath(cfg.TempDir)
	dashboard.SetTelegramTargetVerifier(dashboardTelegramTargetVerifier{client: mtprotoClient})
	dashboard.SetP3Config(p3Config)
	dashboard.SetAccountStore(accountStore)
	if cfg.Y2APythonPath != "" && cfg.Y2ABridgePath != "" && cfg.Y2ACookieRoot != "" {
		dashboard.SetY2ACookieUI(ops.NewY2ACookieUI(cfg.Y2APythonPath, cfg.Y2ABridgePath, cfg.Y2ACookieRoot))
	}
	youtubeCookieCheckRuntime := strings.TrimSpace(cfg.YouTubeJSRuntime)
	if youtubeCookieCheckRuntime != "" {
		path := strings.TrimSpace(cfg.YouTubeJSRuntimePath)
		if path == "" {
			path = "/usr/bin/node"
		}
		youtubeCookieCheckRuntime += ":" + path
	}
	var cookiePool *cookiepool.Pool
	if cookieManager, cookieErr := ops.NewCookieManager(ops.CookieManagerConfig{
		CheckTargetsFile:      filepath.Join(cfg.StateDir, "cookie-check-targets.json"),
		HealthStatePath:       filepath.Join(cfg.StateDir, "cookie-health.json"),
		GeneralCookies:        cfg.GeneralCookies,
		InstagramCookiesDir:   cfg.InstagramCookiesDir,
		InstagramPoolActive:   cfg.InstagramPoolManifest != "",
		InstagramPoolManifest: cfg.InstagramPoolManifest,
		InstagramPoolScript:   cfg.InstagramPoolScript,
		InstagramPoolPython:   cfg.InstagramPoolPythonExecutable(),
		InstagramPoolStore:    runtimeStore,
		YouTubeCookies:        cfg.YouTubeCookies,
		TikTokCookies:         cfg.TikTokCookies,
		LegacyConfigFile:      cfg.IdolMonitorConfigFile,
		GalleryDLPath:         cfg.GalleryDLPath,
		YTDLPPath:             download.EffectiveYTDLPPath(cfg.YTDLPPath),
		YouTubeJSRuntime:      youtubeCookieCheckRuntime,
	}); cookieErr != nil {
		log.Printf("Cookie settings unavailable: %v", cookieErr)
	} else {
		scopes := cookiepool.BuildScopes(cfg)
		usagePath := filepath.Join(cfg.StateDir, "cookie-usage.json")
		pool, poolErr := cookiepool.New(usagePath, scopes, cookieManager.CookieFiles)
		if poolErr != nil {
			log.Printf("Cookie usage registry unavailable: %v", poolErr)
		} else if files, filesErr := cookieManager.CookieFiles(); filesErr != nil {
			log.Printf("Cookie usage migration unavailable: %v", filesErr)
		} else if migrateErr := pool.Migrate(cookiepool.DefaultMigration(cfg, files, scopes)); migrateErr != nil {
			log.Printf("Cookie usage migration failed: %v", migrateErr)
		} else {
			cookiePool = pool
			cookieManager.SetCookiePool(pool)
			downloader.SetCookiePool(pool)
			pool.SetAlertFunc(notificationDispatcher.Dispatch)
		}
		dashboard.SetCookieManager(cookieManager)
	}
	if cfg.InstagramPoolManifest == "" {
		if instagramCookies, cookieErr := ops.NewInstagramCookieStore(cfg.InstagramCookiesDir); cookieErr != nil {
			log.Printf("Instagram cookie settings unavailable: %v", cookieErr)
		} else {
			dashboard.SetInstagramCookieStore(instagramCookies)
		}
	}
	if cfg.ShowroomConfigFile != "" {
		if showroomBilibili, err := ops.NewShowroomBilibiliStore(cfg.ShowroomConfigFile); err != nil {
			log.Printf("Showroom Bilibili settings unavailable: %v", err)
		} else {
			dashboard.SetShowroomBilibiliStore(showroomBilibili)
		}
		if deliveryConfig, err := ops.NewShowroomDeliveryConfigStore(cfg.ShowroomConfigFile, cfg.ShowroomBiliupConfigFile, cfg.ShowroomAcfunRulesFile); err != nil {
			log.Printf("Showroom delivery naming settings unavailable: %v", err)
		} else {
			dashboard.SetShowroomDeliveryConfigStore(deliveryConfig)
		}
	}
	var streamlinkStore *ops.StreamlinkTargetStore
	if cfg.StreamlinkConfigFile != "" {
		if store, err := ops.NewStreamlinkTargetStore(cfg.StreamlinkConfigFile, cfg.StreamlinkStatusFile); err != nil {
			log.Printf("Streamlink source settings unavailable: %v", err)
		} else {
			streamlinkStore = store
			dashboard.SetStreamlinkTargetStore(store)
			dashboard.SetStreamlinkProber(ops.ExecStreamlinkProber{Path: cfg.StreamlinkPath, Timeout: 15 * time.Second})
		}
	}
	var priorityPeople []ops.Person
	if cfg.IdolMonitorConfigFile != "" {
		if sourcesX, err := ops.NewSourcesXStore(cfg.IdolMonitorConfigFile); err != nil {
			log.Printf("X source settings unavailable: %v", err)
		} else {
			dashboard.SetSourcesXStore(sourcesX)
		}
		if sourcesInstagram, err := ops.NewSourcesStoreForPlatform(cfg.IdolMonitorConfigFile, "instagram"); err != nil {
			log.Printf("Instagram source settings unavailable: %v", err)
		} else {
			dashboard.SetSourcesInstagramStore(sourcesInstagram)
		}
		if sourcesYoutube, err := ops.NewSourcesStoreForPlatform(cfg.IdolMonitorConfigFile, "youtube"); err != nil {
			log.Printf("YouTube source settings unavailable: %v", err)
		} else {
			dashboard.SetSourcesYoutubeStore(sourcesYoutube)
		}
		if sourcesTargets, err := ops.NewSourcesTargetsStore(cfg.IdolMonitorConfigFile); err != nil {
			log.Printf("Monitor targets unavailable: %v", err)
		} else {
			dashboard.SetSourcesTargetsStore(sourcesTargets)
			if len(priorities.Download) > 0 {
				priorityPeople, err = sourcesTargets.People()
				if err != nil {
					log.Printf("Transfer priority person bindings unavailable: %v", err)
				}
			}
		}
	}
	if len(priorities.Download) > 0 {
		dispatcher.SetSourcePriority(makeSourcePriority(priorities.Download, priorityPeople))
	}
	dashboard.SetSourceIdentityResolver(ops.NewExecSourceIdentityResolver(ops.SourceIdentityResolverConfig{
		YTDLPPath:            cfg.YTDLPPath,
		GalleryDLPath:        cfg.GalleryDLPath,
		YouTubeCookies:       cfg.YouTubeCookies,
		GeneralCookies:       cfg.GeneralCookies,
		YouTubeJSRuntime:     cfg.YouTubeJSRuntime,
		YouTubeJSRuntimePath: cfg.YouTubeJSRuntimePath,
		Timeout:              cfg.SourceResolveTimeout,
		MaxConcurrent:        2,
		Catalog:              dashboard.SourceOptions,
	}))
	// The panel UI gets its own loopback listener so it can be exposed at the
	// domain root by Nginx without dragging /forward or /health along.
	apiServer := api.New(taskQueue, taskWorker, taskWorker, taskLedger, cfg.APIToken, nil)
	apiServer.SetMCPMediaPlatforms(downloader.MCPMediaPlatforms())
	apiServer.SetTaskCanceler(taskWorker)
	apiServer.SetSubmitter(dispatcher)
	apiServer.SetManagementNotifier(notificationDispatcher.DispatchManagement)
	// Let the planner honour the panel's per-room delivery rules.
	opsManager.SetRoomRules(accountStore)
	opsManager.SetUploadPriority(priorities.Upload)
	var collectorRuntime *collectors.Runtime
	recorder, recorderErr := configuredRecorder(cfg, runtimeStore, opsManager, dispatcher)
	if recorderErr != nil {
		log.Fatalf("configure recorder: %v", recorderErr)
	}
	if recorder != nil {
		dir := os.Getenv("GOTORELAY_SHOWROOM_DIR")
		if dir == "" && cfg.DataDir != "" {
			dir = filepath.Join(cfg.DataDir, "showroom")
		}
		if dir == "" {
			dir = "/opt/showroom-recorder/config"
		}
		owner, err := store.LockShowroomUploader(dir)
		if err != nil {
			log.Fatal("Showroom uploader lock unavailable; native recording blocked")
		}
		defer owner.Close()
	}
	generic, err := openStreamlinkRuntime(cfg, streamlinkStore, runtimeStore, taskLedger, recordingSink{opsManager, dispatcher})
	if err != nil {
		log.Fatalf("configure native streamlink: %v", err)
	}
	var collectorArchive *collectors.ArchiveStore
	var collectorReplay *collectors.ReplayCoordinator
	var qqRuntime *qqlink.Fleet
	var replayErr error
	if len(cfg.CollectorSources) > 0 {
		collectorReplayCache, cacheErr := collectors.NewSQLiteReplayCacheStore(runtimeStore, cfg.CollectorMediaDir)
		if cacheErr != nil {
			log.Fatalf("init collector replay cache: %v", cacheErr)
		}
		qqRuntime, cacheErr = qqlink.Open(filepath.Join(cfg.StateDir, "qq-link", "config.json"), collectorReplayCache)
		if cacheErr != nil {
			// An optional QQ integration must never take Telegram offline.
			log.Printf("QQ LINK disabled: %v", cacheErr)
		}
		collectorRuntime, collectorArchive, err = collectorbootstrap.NewConfiguredRuntime(context.Background(), collectorbootstrap.Config{
			Config:              cfg,
			CredentialResolver:  credentialResolver,
			Planner:             opsManager,
			Submitter:           dispatcher,
			Ledger:              taskLedger,
			ReplayCache:         collectorReplayCache,
			CollectorStore:      runtimeStore,
			InstagramPoolRunner: poolRunner,
			ShowroomRecorder:    recorder,
			CookiePool:          cookiePool,
			NotifyLive:          notificationDispatcher.DispatchManagement,
		})
		if err != nil {
			log.Fatalf("init native collectors: %v", err)
		}
		collectorRuntime.SetLINKAlert(notificationDispatcher.Dispatch)
		collectorRuntime.SetEventDispatcher(notificationDispatcher.Dispatch)
		if notificationPeople != nil {
			collectorRuntime.SetPersonResolver(notificationPeople.PersonDisplayNameForSource)
		}
		if qqRuntime != nil {
			if qqSettings != nil {
				qqRuntime.SetConfigUpdatedHook(qqSettings.MarkRuntimeLoaded)
			}
			qqRuntime.SetHistoryRefresher(qqHistoryRefresher{collector: collectorRuntime, cache: collectorReplayCache})
		}
		dashboard.SetCollectorStores(collectorRuntime.StateStore(), collectorArchive)
		dashboard.SetCollectorRuntime(collectorRuntime)
		importTalkVaultReplayCaches(cfg, collectorReplayCache)
		collectorReplay, replayErr = collectors.NewReplayCoordinator(collectors.ReplayConfig{
			Persistence: runtimeStore,
			History:     collectorReplayCache,
			Deliverer:   taskWorker,
			OnUncertain: func(ctx context.Context, record collectors.ReplayRecord, externalKey, reason string) {
				message := fmt.Sprintf("回放单条消息已隔离（未自动重发，源媒体保留）：source=%s target=%s key=%s reason=%s", record.SourceKey, record.TargetID, externalKey, reason)
				_ = notificationDispatcher.DispatchManagement(ctx, message)
			},
		})
		if replayErr != nil {
			log.Fatalf("init collector replay ledger: %v", replayErr)
		}
		if !collectorRuntime.SetReplayCacheObserver(collectorReplay) {
			log.Fatalf("attach collector replay cache observer")
		}
		dashboard.SetCollectorReplay(collectorReplay)
		nativeSeeds, nativeYouTubeLiveSeeds, nativeInstagramStreams := buildNativeSourceSeeds(cfg.CollectorSources)
		report := dashboard.SetNativeSourceSeeds(nativeSeeds)
		dashboard.SetNativeYouTubeLiveSources(nativeYouTubeLiveSeeds)
		dashboard.SetNativeInstagramStreams(nativeInstagramStreams)
		dashboard.AttachCollectorSourceControl()
		log.Printf("native source registry import: imported=%d existing=%d skipped=%d errors=%d", report.Imported, report.Existing, report.Skipped, len(report.Errors))
	}
	if strings.TrimSpace(*refreshReplaySource) != "" || strings.TrimSpace(*refreshReplayRoom) != "" {
		if strings.TrimSpace(*refreshReplaySource) == "" || strings.TrimSpace(*refreshReplayRoom) == "" {
			log.Fatal("refresh replay source and room must be provided together")
		}
		if collectorRuntime == nil || collectorReplay == nil {
			log.Fatal("collector replay is not configured")
		}
		updated, missing, refreshErr := collectorRuntime.RefreshReplayTimestamps(context.Background(), *refreshReplaySource, *refreshReplayRoom, collectorReplay.RefreshCachedTimestamps)
		log.Printf("replay timestamp refresh: source=%s room=%s updated=%d missing=%d", strings.TrimSpace(*refreshReplaySource), strings.TrimSpace(*refreshReplayRoom), updated, missing)
		if refreshErr != nil {
			log.Fatalf("refresh replay timestamps: %v", refreshErr)
		}
		if missing > 0 {
			log.Fatalf("refresh replay timestamps incomplete: missing=%d", missing)
		}
		return
	}
	legacyReport := dashboard.ImportLegacySourceMetadata()
	log.Printf("legacy source registry import: imported=%d existing=%d skipped=%d errors=%d", legacyReport.Imported, legacyReport.Existing, legacyReport.Skipped, len(legacyReport.Errors))
	apiServer.SetPlanner(opsManager)
	apiServer.SetShowroomBilibiliViaGotoBot(cfg.ShowroomBilibiliViaGotoBot)
	apiServer.SetShowroomOpenListViaGotoBot(cfg.ShowroomOpenListViaGotoBot)
	forwardAllowedRoots := append([]string(nil), cfg.ForwardAllowedRoots...)
	if streamlinkStore != nil {
		if outputDir, err := streamlinkStore.OutputDir(); err != nil {
			log.Printf("Streamlink output directory unavailable for forward allow-list: %v", err)
		} else if outputDir != "" {
			forwardAllowedRoots = append(forwardAllowedRoots, outputDir)
		}
	}
	apiServer.SetForwardAllowedRoots(forwardAllowedRoots)
	apiServer.SetP3RouteProvider(ops.NewUnifiedRouteProvider(p3Config, accountStore))
	if cfg.P3Enabled {
		apiServer.SetIntegrationToken(cfg.IntegrationToken)
	}
	var mcpProvider mcpapi.QueryProvider
	if cfg.MCPEnabled {
		mcpProvider, err = mcpapi.NewBusinessProvider(taskLedger, dashboard, cfg.MCPToken, cfg.MCPReadKey, cfg.MCPOwner, cfg.MCPNode)
		if err != nil {
			log.Fatalf("MCP provider init: %v", err)
		}
		p := mcpProvider.(*mcpapi.LedgerProvider)
		if cfg.MCPOwnerDirectMode {
			p.SetOwnerDirectMode(true)
		}
		if cfg.MCPWriteEnabled {
			actionConfig := mcpaction.Config{Path: filepath.Join(cfg.StateDir, "mcp-actions", "operations.json"), Owner: cfg.MCPOwner, Node: cfg.MCPNode, Identity: cfg.MCPWriteIdentity, Scopes: cfg.MCPWriteScopes, Grants: cfg.MCPActionGrants, OwnerDirectMode: cfg.MCPOwnerDirectMode}
			if cfg.PythonMonitorControlEnabled {
				apiServer.SetMCPPythonForwardValidator(cfg.PythonMonitorControlKey, p.ValidatePythonForward)
			}
			actions, actionErr := p.OpenActions(apiServer, actionConfig, cfg.MCPReadKey, cfg.MCPWriteToken)
			if actionErr != nil {
				log.Fatalf("MCP action init: %v", actionErr)
			}
			defer actions.Close()
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	commandHandler.SetLifecycleContext(ctx)
	telegram.CleanupStaleHLSDLTempDirs()

	uiMux := http.NewServeMux()
	dashboard.Register(uiMux)
	control, err := server.Bind(cfg, apiServer.HTTPServer(), uiMux, mcpProvider)
	if err != nil {
		log.Fatalf("control plane startup failed: %v", err)
	}
	defer control.Close()
	fatalControlPlane := control.Serve()

	taskJanitor := tasks.NewJanitorWithRoots(taskLedger, []string{cfg.TempDir, cfg.CollectorMediaDir}, 5*time.Minute)
	taskJanitor.SetPrunePolicy(tasks.PrunePolicy{Retention: cfg.TaskLedgerRetention, MaxRecords: cfg.TaskLedgerMaxRecords})
	go taskJanitor.Run(ctx)

	if collectorRuntime != nil && strings.TrimSpace(cfg.ShowroomDashboardFile) != "" {
		// Go-native SHOWROOM dashboard projection: the single Go process now owns
		// the panel file that the retired Python recorder used to write.
		projector := showroom.NewDashboardProjector(cfg.ShowroomDashboardFile, cfg.ShowroomRoomNames, collectorRuntime.StateStore())
		go projector.RunLoop(60*time.Second, ctx.Done())
		log.Print("showroom dashboard projector started")
	}

	if collectorRuntime != nil {
		if n := dashboard.ReconcileNativeAppliedSourceStates(collectorRuntime.SourceKeys(), collectorRuntime.PausedSourceKeys()); n > 0 {
			log.Printf("showroom source registry: marked %d active native sources applied", n)
		}
	}

	queueCtx, queueCancel := context.WithCancel(context.Background())
	defer queueCancel()
	var queueWG sync.WaitGroup
	queueWG.Add(3)
	go func() {
		defer queueWG.Done()
		if err := dispatcher.Run(queueCtx); err != nil && queueCtx.Err() == nil {
			log.Printf("task dispatcher stopped with error: %v", err)
			stop()
		}
	}()
	go func() {
		defer queueWG.Done()
		if err := queueBackend.Run(queueCtx, taskWorker); err != nil && queueCtx.Err() == nil {
			log.Printf("task queue backend stopped with error: %v", err)
			stop()
		}
	}()
	go func() {
		defer queueWG.Done()
		taskWorker.RunCollectionReconciler(queueCtx, biliupUploader, 30*time.Second)
	}()
	dispatcher.Wake()
	native, ok := recorder.(media.StreamlinkRecorder)
	var drained chan struct{}
	if generic != nil {
		drained = make(chan struct{})
		go func() { defer close(drained); generic.run(ctx) }()

		native, ok = generic.recorder, true
	}
	if ok {
		queueWG.Add(1)
		go func() {
			defer queueWG.Done()
			if err := recoverReadyRecordings(queueCtx, runtimeStore, native, cfg); err != nil && queueCtx.Err() == nil {
				log.Printf("recording recovery could not enumerate staged files: %v", err)
			}
		}()
	}

	go func() {
		if err := mtprotoClient.Run(ctx); err != nil {
			log.Printf("telegram client stopped with error: %v", err)
			stop()
		}
	}()
	if collectorRuntime != nil {
		if qqRuntime != nil {
			// Persist the first-enable boundary before source polling can start.
			if err := qqRuntime.Initialize(); err != nil {
				log.Printf("QQ LINK initialization failed: %v", err)
			} else {
				if qqSettings != nil {
					qqSettings.MarkRuntimeLoaded()
				}
				go qqRuntime.Run(ctx)
				log.Print("QQ LINK enabled: cached delivery; bound targets may refresh scoped history")
			}
		}
		go func() {
			if err := collectorRuntime.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("native collectors stopped with error: %v", err)
				stop()
			}
		}()
	}

	// Wait for a shutdown signal, or for a control-plane server to fail. The
	// failure path cancels the root context so the queue, workers and Telegram
	// client stop through the same normal shutdown path, then the process exits
	// non-zero so systemd restarts it.
	var controlPlaneErr error
	select {
	case <-ctx.Done():
		log.Printf("shutdown requested")
	case controlPlaneErr = <-fatalControlPlane:
		log.Printf("control plane failed: %v", controlPlaneErr)
		stop()
	}
	if collectorRuntime != nil {
		collectorRuntime.Close()
	}
	queueCancel()
	if drained != nil {
		<-drained
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownGracePeriod)
	defer shutdownCancel()
	if err := control.Shutdown(shutdownCtx); err != nil {
		log.Printf("control plane shutdown error: %v", err)
	}
	if err := queueBackend.Shutdown(shutdownCtx); err != nil {
		log.Printf("task queue shutdown error: %v", err)
	}
	done := make(chan struct{})
	go func() { queueWG.Wait(); close(done) }()
	select {
	case <-done:
		log.Printf("task queue drained")
	case <-shutdownCtx.Done():
		log.Printf("shutdown grace period exceeded")
	}
	if controlPlaneErr != nil {
		log.Fatalf("exiting after control plane failure: %v", controlPlaneErr)
	}
}

type qqHistoryRefresher struct {
	collector *collectors.Runtime
	cache     *collectors.ReplayCacheStore
}

func (r qqHistoryRefresher) Refresh(ctx context.Context, target qqlink.TargetConfig) error {
	if r.collector == nil || r.cache == nil {
		return errors.New("LINK history cache is unavailable")
	}
	for platform, rooms := range target.Rooms {
		for _, room := range rooms {
			count := 0
			log.Printf("QQ LINK group %s source history scan started for %s:%s from %s", target.ID, platform, room, target.NotBefore.UTC().Format(time.RFC3339))
			err := r.collector.ReplayByRoomSince(ctx, platform, room, target.NotBefore, func(ctx context.Context, post collectors.CollectedPost) error {
				if post.PublishedAt.IsZero() {
					return errors.New("LINK history post has no source timestamp")
				}
				if !target.NotBefore.IsZero() && post.PublishedAt.Before(target.NotBefore) {
					return nil
				}
				prepared, paths, err := r.collector.PrepareReplayMedia(ctx, post)
				if err != nil {
					return err
				}
				if err := r.cache.Store(prepared, paths); err != nil {
					return err
				}
				count++
				return nil
			})
			if err != nil {
				return fmt.Errorf("%s:%s: %w", platform, room, err)
			}
			log.Printf("QQ LINK group %s history refreshed for %s:%s: %d eligible posts", target.ID, platform, room, count)
		}
	}
	return nil
}

func importTalkVaultReplayCaches(cfg config.Config, cache *collectors.ReplayCacheStore) {
	if cache == nil {
		return
	}
	for _, source := range cfg.CollectorSources {
		if strings.ToLower(strings.TrimSpace(source.Platform)) != "melink" {
			continue
		}
		rooms := append([]string(nil), source.RoomIDs...)
		if len(rooms) == 0 && strings.TrimSpace(source.RoomID) != "" {
			rooms = append(rooms, source.RoomID)
		}
		for _, roomID := range rooms {
			roomID = strings.TrimSpace(roomID)
			if roomID == "" {
				continue
			}
			directory, err := melink.TalkVaultReplayCacheDirectory(cfg.CollectorMediaDir, source.AccountID, roomID)
			if err != nil {
				log.Printf("ME LINK replay cache path unavailable for room %s: %v", roomID, err)
				continue
			}
			imported, err := melink.ImportTalkVaultReplayCache(cache, directory)
			if errors.Is(err, os.ErrNotExist) {
				log.Printf("ME LINK replay cache is not imported for room %s", roomID)
				continue
			}
			if err != nil {
				log.Printf("ME LINK replay cache import failed for room %s: %v", roomID, err)
				continue
			}
			log.Printf("ME LINK replay cache imported for room %s: %d messages", roomID, imported)
		}
	}
}

func buildNativeSourceSeeds(sources []config.CollectorSourceConfig) ([]ops.Source, []ops.Source, map[string][]string) {
	nativeSeeds := make([]ops.Source, 0, len(sources))
	nativeYouTubeLiveSeeds := make([]ops.Source, 0)
	nativeInstagramStreams := make(map[string][]string)
	for _, configured := range sources {
		platform := strings.ToLower(strings.TrimSpace(configured.Platform))
		if (platform == "melink" || platform == "joylink") && len(configured.RoomIDs) > 0 {
			for _, roomID := range configured.RoomIDs {
				roomID = strings.TrimSpace(roomID)
				if roomID == "" {
					continue
				}
				nativeSeeds = append(nativeSeeds, ops.Source{
					Platform:  platform,
					AccountID: roomID,
					RoomID:    roomID,
					Enabled:   configured.Enabled,
				})
			}
			continue
		}
		accountID := strings.TrimSpace(configured.AccountID)
		roomID := strings.TrimSpace(configured.RoomID)
		if platform == "showroom" {
			if accountID == "" {
				accountID = roomID
			}
			if roomID == "" {
				roomID = accountID
			}
		}
		seed := ops.Source{
			Platform:   strings.TrimSpace(configured.Platform),
			AccountID:  accountID,
			RoomID:     roomID,
			TargetURL:  strings.TrimSpace(configured.TargetURL),
			StatusURL:  strings.TrimSpace(configured.StatusURL),
			StatusPath: strings.TrimSpace(configured.StatusPath),
			StartDate:  strings.TrimSpace(configured.StartDate),
			Enabled:    configured.Enabled,
		}
		nativeSeeds = append(nativeSeeds, seed)
		if platform == "instagram" {
			streams := append([]string(nil), configured.InstagramStreams...)
			if len(streams) == 0 {
				streams = []string{"stories"}
			}
			streamKey := strings.TrimPrefix(accountID, "@")
			nativeInstagramStreams[streamKey] = streams
		}
		if platform == "youtube" && configured.MonitorLive {
			nativeYouTubeLiveSeeds = append(nativeYouTubeLiveSeeds, seed)
		}
	}
	return nativeSeeds, nativeYouTubeLiveSeeds, nativeInstagramStreams
}

// openListTargetSyncer keeps the running uploader aligned with the persisted
// WebUI target list. Disabled or removed targets are dropped immediately so a
// stale target cannot keep accepting uploads after an operator turns it off.
type openListTargetSyncer struct {
	store    *ops.AccountStore
	uploader *deliveryruntime.OpenListUploader
}

func (s openListTargetSyncer) Refresh() {
	active := make(map[string]bool)
	for _, target := range s.store.OpenListTargets() {
		if !target.Enabled {
			continue
		}
		active[target.ID] = true
		s.uploader.SetTarget(deliveryruntime.OpenListTargetConfig{
			ID: target.ID, DisplayName: target.DisplayName, BaseURL: target.BaseURL,
			PublicBaseURL: target.PublicBaseURL,
			MountPath:     target.MountPath, AccountID: target.AccountID,
			VerifyMode: target.VerifyMode, MaxConcurrency: target.MaxConcurrency,
		})
	}
	for _, id := range s.uploader.TargetIDs() {
		if !active[id] {
			s.uploader.DeleteTarget(id)
		}
	}
}

func (s openListTargetSyncer) RefreshOpenListTargets() { s.Refresh() }

// resolveDataDirectory preserves the pre-unification config.yaml lookup while
// letting GOTORELAY_DATA_DIR (or -data-dir) select the unified tree.
func resolveDataDirectory(configFlag, dataDirFlag string) (datadir.Resolution, error) {
	configPath := strings.TrimSpace(configFlag)
	explicitData := strings.TrimSpace(dataDirFlag) != "" || strings.TrimSpace(os.Getenv(datadir.EnvDataDir)) != ""
	if configPath == "" && !explicitData {
		cwd, cwdErr := os.Getwd()
		if cwdErr != nil {
			return datadir.Resolution{}, cwdErr
		}
		candidates := []string{filepath.Join(cwd, "config.yaml")}
		if exe, exeErr := os.Executable(); exeErr == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(exe), "config.yaml"))
		}
		for _, candidate := range candidates {
			if info, statErr := os.Stat(candidate); statErr == nil && info.Mode().IsRegular() {
				configPath = candidate
				break
			}
		}
	}
	return datadir.Resolve(datadir.Options{
		ExplicitRoot:       dataDirFlag,
		ConfigPath:         configPath,
		ConfigPathExplicit: strings.TrimSpace(configFlag) != "",
	})
}

func ensureDirs(cfg config.Config) error {
	dirs := []string{
		cfg.WorkDir,
		cfg.DownloadsDir,
		cfg.TempDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// The state directory holds sessions, cookies, tokens and the task ledger,
	// so it is owner-only rather than world-readable. Existing deployments may
	// already have it (and its files) world-readable, so they are tightened
	// best-effort here rather than requiring a manual chmod on upgrade.
	if err := state.EnsurePrivateDir(cfg.StateDir); err != nil {
		return err
	}
	for _, path := range stateFiles(cfg) {
		state.HardenPath(path)
	}
	return nil
}

// The state file names below are the single source of truth for both the store
// constructors and the startup permission hardening sweep. Keeping them in one
// place prevents the hardening list from silently drifting away from the files
// that are actually written.
func whitelistStatePath(cfg config.Config) string {
	return filepath.Join(cfg.StateDir, "whitelist.json")
}

func recentTasksStatePath(cfg config.Config) string {
	return filepath.Join(cfg.StateDir, "tasks-recent.json")
}

func taskLedgerStatePath(cfg config.Config) string {
	return filepath.Join(cfg.StateDir, "task-ledger.json")
}

func runtimeConfigStatePath(cfg config.Config) string {
	return filepath.Join(cfg.StateDir, "config.json")
}

// stateFiles lists the sensitive state paths a previous deployment may have
// created with wider permissions.
func stateFiles(cfg config.Config) []string {
	return []string{
		whitelistStatePath(cfg),
		recentTasksStatePath(cfg),
		taskLedgerStatePath(cfg),
		runtimeConfigStatePath(cfg),
		cfg.OpsTargetsFile,
		cfg.OpsRoutesFile,
		cfg.OpsAuditFile,
		cfg.OpsAccountsFile,
		cfg.SessionFile,
	}
}

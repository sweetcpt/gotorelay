// Package bootstrap assembles concrete platform adapters without making the
// core collectors package import its platform subpackages.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	core "gotobot/internal/collector"
	"gotobot/internal/collector/instagram"
	"gotobot/internal/collector/melink"
	"gotobot/internal/collector/showroom"
	"gotobot/internal/collector/tiktok"
	"gotobot/internal/collector/tiktoklive"
	"gotobot/internal/collector/x"
	"gotobot/internal/collector/youtube"
	"gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/security/credentials"
	storepkg "gotobot/internal/store"
)

type Config struct {
	Config             config.Config
	CredentialResolver *credentials.Resolver
	Planner            tasks.Planner
	Submitter          core.RecordSubmitter
	Ledger             *tasks.Ledger
	HTTPClient         *http.Client
	ReplayCache        *core.ReplayCacheStore
	CookiePool         *cookiepool.Pool
	// InstagramPoolRunner must be injected when a shared SQLite pool is enabled.
	InstagramPoolRunner instagram.InstagramPoolRunner
	// CollectorStore enables record-level SQLite archive and replay persistence.
	// The main program owns the database lifecycle and injects its opened store.
	CollectorStore *storepkg.Store
	// ShowroomRecorder is the main-program injection boundary for the native
	// recorder. Nil preserves the existing external recorder service path.
	ShowroomRecorder media.Recorder
	// NotifyLive receives the one-per-session Showroom live notice. It is
	// optional; without it the collector still records and delivers.
	NotifyLive func(context.Context, string) error

	// EventDispatcher sends Telegram fetch-stage notifications when provided.
	EventDispatcher func(ctx context.Context, eventType, message string) error
}

func NewConfiguredRuntime(ctx context.Context, cfg Config) (*core.Runtime, *core.ArchiveStore, error) {
	if ctx == nil {
		return nil, nil, errors.New("collector bootstrap context is nil")
	}
	if cfg.Planner == nil || cfg.Submitter == nil {
		return nil, nil, errors.New("collector bootstrap task boundary is not configured")
	}
	statePath, err := absoluteConfiguredPath(cfg.Config.CollectorStateFile)
	if err != nil {
		return nil, nil, err
	}
	mediaRoot, err := absoluteConfiguredPath(cfg.Config.CollectorMediaDir)
	if err != nil {
		return nil, nil, err
	}
	var stateStore *core.StateStore
	if cfg.CollectorStore != nil {
		stateStore, err = core.NewSQLiteStateStore(cfg.CollectorStore)
	} else {
		stateStore, err = core.NewStateStore(statePath)
	}
	if err != nil {
		return nil, nil, err
	}
	var archive *core.ArchiveStore
	if cfg.CollectorStore != nil {
		archive, err = core.NewSQLiteArchiveStore(cfg.CollectorStore, mediaRoot)
	} else {
		archivePath, pathErr := absoluteConfiguredPath(cfg.Config.CollectorArchiveFile)
		if pathErr != nil {
			return nil, nil, pathErr
		}
		archive, err = core.NewArchiveStore(core.ArchiveConfig{Path: archivePath, MediaRoot: mediaRoot})
	}
	if err != nil {
		return nil, nil, err
	}
	if cfg.ReplayCache == nil && cfg.CollectorStore != nil {
		cfg.ReplayCache, err = core.NewSQLiteReplayCacheStore(cfg.CollectorStore, mediaRoot)
		if err != nil {
			return nil, nil, err
		}
	}
	if err := validateLINKSourceIsolation(cfg.Config); err != nil {
		return nil, nil, err
	}
	mediaClient := cfg.HTTPClient
	if mediaClient == nil {
		mediaClient = &http.Client{Timeout: 10 * time.Minute}
	}
	var translator core.Translator
	if strings.TrimSpace(cfg.Config.CollectorTranslationAPIKeyRef) != "" {
		apiKey, secretErr := resolveSecret(ctx, cfg.CredentialResolver, cfg.Config.CollectorTranslationAPIKeyRef)
		if secretErr != nil {
			return nil, nil, fmt.Errorf("resolve collector translation credential: %w", secretErr)
		}
		translator, err = core.NewConfiguredTranslator(core.TranslatorConfig{
			Provider:         cfg.Config.CollectorTranslationProvider,
			APIKey:           apiKey,
			APIKeyHeader:     cfg.Config.CollectorTranslationAPIKeyHeader,
			Endpoint:         cfg.Config.CollectorTranslationEndpoint,
			Model:            cfg.Config.CollectorTranslationModel,
			TargetLanguage:   cfg.Config.CollectorTranslationTargetLanguage,
			Prompt:           cfg.Config.CollectorTranslationPrompt,
			HTTPClient:       mediaClient,
			MaxResponseBytes: cfg.Config.CollectorTranslationMaxResponseBytes,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("configure collector translation: %w", err)
		}
	}
	directMediaDownloader := core.NewMediaDownloader(mediaClient, cfg.Config.CollectorMaxMediaBytes)
	mediaRouter := newPlatformMediaDownloader(directMediaDownloader)
	handler := core.NewArchivePostHandler(archive, directMediaDownloader, core.NewPostSubmitter(cfg.Planner, cfg.Submitter), core.ArchiveHandlerConfig{MediaRoot: mediaRoot, Translator: translator, PostMediaDownloader: mediaRouter, ReplayCache: cfg.ReplayCache, LiveNotifier: cfg.NotifyLive})
	runtime := core.NewRuntime(stateStore, core.RetryPolicy{BaseDelay: time.Second, MaxDelay: 15 * time.Minute}, time.Now)
	runtime.SetHandler(handler)
	ready := false
	defer func() {
		if !ready {
			runtime.Close()
		}
	}()
	configured := make(map[string]bool)
	for _, source := range cfg.Config.CollectorSources {
		if !source.Enabled && !source.ManualReplay {
			continue
		}
		collector, schedule, cleanup, err := buildSource(ctx, cfg, source, mediaRouter, handler, archive, stateStore, mediaRoot)
		if err != nil {
			return nil, nil, fmt.Errorf("configure collector %s/%s: %w", source.Platform, source.AccountID, err)
		}
		if collector == nil {
			continue
		}
		runtime.AddCleanup(cleanup)
		key := collector.SourceKey()
		if configured[key] {
			platform, _, _ := strings.Cut(key, ":")
			return nil, nil, fmt.Errorf("duplicate native collector account for platform %q", platform)
		}
		configured[key] = true
		runtime.AddSchedule(core.RuntimeSchedule{Collector: collector, Interval: schedule.interval, Jitter: schedule.jitter, Paused: !source.Enabled})
	}
	ready = true
	return runtime, archive, nil
}

type sourceSchedule struct {
	interval time.Duration
	jitter   time.Duration
}

func sourceScheduleFor(global config.Config, source config.CollectorSourceConfig) sourceSchedule {
	platform := strings.ToLower(strings.TrimSpace(source.Platform))
	isLINK := platform == "joylink" || platform == "melink" || platform == "lovelink"
	interval := source.PollInterval
	if interval <= 0 {
		if platform == "youtube" && source.MonitorLive {
			interval = 10 * time.Minute
		} else if isLINK {
			interval = 35 * time.Minute
		} else if platform == "instagram" {
			interval = instagramScheduleMin(source.InstagramStreams)
		} else {
			interval = global.CollectorPollInterval
		}
	}
	jitter := source.Jitter
	if jitter <= 0 && !isLINK {
		if platform == "instagram" && source.PollInterval <= 0 {
			jitter = instagramScheduleMin(source.InstagramStreams)
		} else {
			jitter = global.CollectorJitter
		}
	}
	return sourceSchedule{interval: interval, jitter: jitter}
}

func instagramScheduleMin(streams []string) time.Duration {
	if len(streams) == 0 {
		return 6 * time.Hour
	}
	minimum := 24 * time.Hour
	for _, stream := range streams {
		switch strings.ToLower(strings.TrimSpace(stream)) {
		case "stories":
			minimum = min(minimum, 6*time.Hour)
		case "feed_reels":
			minimum = min(minimum, 12*time.Hour)
		}
	}
	return minimum
}

func normalizedInstagramStreams(streams []string) ([]string, error) {
	if len(streams) == 0 {
		return []string{"stories"}, nil
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(streams))
	for _, raw := range streams {
		stream := strings.ToLower(strings.TrimSpace(raw))
		if stream != "stories" && stream != "feed_reels" {
			return nil, errors.New("instagram_streams entries must be stories or feed_reels")
		}
		if seen[stream] {
			return nil, errors.New("instagram_streams contains a duplicate stream")
		}
		seen[stream] = true
		result = append(result, stream)
	}
	return result, nil
}

func buildSource(ctx context.Context, cfg Config, source config.CollectorSourceConfig, mediaRouter *platformMediaDownloader, handler core.PostHandler, archive *core.ArchiveStore, stateStore *core.StateStore, mediaRoot string) (core.Collector, sourceSchedule, func(), error) {
	platform := strings.ToLower(strings.TrimSpace(source.Platform))
	if source.MonitorLive && platform != "youtube" {
		return nil, sourceSchedule{}, nil, errors.New("monitor_live is supported only for YouTube sources")
	}
	if platform == "instagram" && cfg.Config.InstagramPoolManifest != "" {
		if cfg.InstagramPoolRunner == nil {
			return nil, sourceSchedule{}, nil, errors.New("Instagram SQLite pool discovery runner is not configured")
		}
	}
	if platform == "instagram" {
		streams, streamErr := normalizedInstagramStreams(source.InstagramStreams)
		if streamErr != nil {
			return nil, sourceSchedule{}, nil, streamErr
		}
		source.InstagramStreams = streams
	}
	accountID := strings.TrimSpace(source.AccountID)
	if (platform == "x" || platform == "instagram") && accountID != "" &&
		strings.Trim(accountID, "0123456789") == "" && strings.TrimSpace(source.TargetURL) == "" {
		return nil, sourceSchedule{}, nil, errors.New("numeric social account ID requires an explicit profile target URL")
	}
	source = effectiveLINKSource(cfg.Config, source)
	schedule := sourceScheduleFor(cfg.Config, source)
	interval, jitter := schedule.interval, schedule.jitter
	var cleanups []func()
	cleanup := func() {
		for index := len(cleanups) - 1; index >= 0; index-- {
			cleanups[index]()
		}
	}
	cookieFile, cookieCleanup, err := resolveSourceCookieFile(ctx, cfg, platform, source.CookieRef)
	if err != nil {
		return nil, sourceSchedule{}, nil, err
	}
	if cookieCleanup != nil {
		cleanups = append(cleanups, cookieCleanup)
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		timeout := cfg.Config.SourceResolveTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	var collector core.Collector
	switch platform {
	case "melink", "joylink", "lovelink":
		collector, err = buildLINK(ctx, cfg, source, httpClient, platform)
	case "youtube":
		resolver := youtube.ChannelResolver(youtube.HTTPChannelResolver{HTTPClient: httpClient})
		youtubeConfig := youtube.Config{AccountID: accountID, TargetURL: source.TargetURL, RSSURLTemplate: source.RSSURLTemplate, HTTPClient: httpClient, Resolver: resolver, MinInterval: cfg.Config.CollectorRequestMinInterval}
		if source.MonitorLive {
			if strings.TrimSpace(source.TargetURL) == "" {
				err = errors.New("monitor_live requires an explicit YouTube channel target_url")
			} else if strings.TrimSpace(cfg.Config.YTDLPPath) == "" {
				err = errors.New("monitor_live requires yt_dlp_path")
			} else {
				youtubeConfig.LiveEnabled = true
				youtubeConfig.LiveProbe = youtube.YTDLPLiveProbe{Path: cfg.Config.YTDLPPath, CookieFile: cookieFile}
			}
		}
		if err == nil {
			collector, err = youtube.NewCollector(youtubeConfig)
		}
	case "x":
		if source.TargetURL == "" {
			source.TargetURL = "https://x.com/" + strings.TrimPrefix(accountID, "@")
		}
		collector, err = x.NewCollector(x.Config{AccountID: accountID, TargetURL: source.TargetURL, StartDate: source.StartDate, Limit: source.FetchLimit, CookieFile: cookieFile, GalleryDLPath: cfg.Config.GalleryDLPath, YTDLPPath: cfg.Config.YTDLPPath, CookiePool: cfg.CookiePool, CookieScope: cookiepool.CollectorScopeID(platform, accountID)})
	case "instagram":
		if source.TargetURL == "" {
			source.TargetURL = "https://www.instagram.com/" + strings.TrimPrefix(accountID, "@") + "/"
		}
		if source.InstagramPublicThirdParty {
			if mediaRouter == nil {
				err = errors.New("public Instagram media router is missing")
				break
			}
			public := newPublicInstagramClient(cfg.Config.CollectorMaxMediaBytes)
			collector, err = instagram.NewCollector(instagram.Config{AccountID: accountID, TargetURL: source.TargetURL, Limit: source.FetchLimit, Streams: source.InstagramStreams, PublicStories: public})
			if err == nil {
				mediaRouter.registerPublicInstagram(accountID, public)
			}
			break
		}
		// Source streams retain independent cursors/baselines while sharing one
		// account identity, owner gate and source-level schedule.
		collector, err = instagram.NewCollector(instagram.Config{AccountID: accountID, TargetURL: source.TargetURL, Limit: source.FetchLimit, CookieFile: cookieFile, GalleryDLPath: cfg.Config.GalleryDLPath, YTDLPPath: cfg.Config.YTDLPPath, IncludeStory: source.IncludeStory, StoriesOnly: true, CookiePool: cfg.CookiePool, CookieScope: cookiepool.CollectorScopeID(platform, accountID), PoolManifest: cfg.Config.InstagramPoolManifest, PoolSleepMin: cfg.Config.InstagramRequestSleepMin, PoolSleepMax: cfg.Config.InstagramRequestSleepMax, Streams: source.InstagramStreams, PoolRunner: cfg.InstagramPoolRunner})
	case "tiktok":
		if source.TargetURL == "" {
			source.TargetURL = "https://www.tiktok.com/@" + strings.TrimPrefix(accountID, "@")
		}
		tiktokProxy := firstNonEmpty(source.Proxy, cfg.Config.Proxy)
		collector, err = tiktok.NewCollector(tiktok.Config{
			AccountID:   accountID,
			TargetURL:   source.TargetURL,
			Limit:       source.FetchLimit,
			StartDate:   source.StartDate,
			Proxy:       tiktokProxy,
			CookieFile:  cookieFile,
			YTDLPPath:   cfg.Config.YTDLPPath,
			CookiePool:  cfg.CookiePool,
			CookieScope: cookiepool.CollectorScopeID(platform, accountID),
		})
		if err == nil {
			mediaDownloader, mediaErr := tiktok.NewMediaDownloader(tiktok.MediaDownloaderConfig{
				HTTPClient:    httpClient,
				Direct:        mediaRouter.direct,
				YTDLPPath:     cfg.Config.YTDLPPath,
				YTDLPProxy:    tiktokProxy,
				CookieFile:    cookieFile,
				MaxMediaBytes: cfg.Config.CollectorMaxMediaBytes,
				ValidateMedia: tiktok.NewFFprobeValidator(cfg.Config.FFprobePath, nil),
				CookiePool:    cfg.CookiePool,
				CookieScope:   cookiepool.CollectorScopeID(platform, accountID),
			})
			if mediaErr != nil {
				err = mediaErr
			} else {
				mediaRouter.registerTikTok(collector.SourceKey(), mediaDownloader)
			}
		}
		if err == nil && strings.TrimSpace(source.LegacyTikTokStateFile) != "" {
			legacyPath, pathErr := absoluteConfiguredPath(source.LegacyTikTokStateFile)
			if pathErr != nil {
				err = pathErr
			} else {
				_, err = tiktok.ImportLegacyStateFile(legacyPath, accountID, source.TargetURL, stateStore, archive, cfg.Ledger)
			}
		}
	case "showroom":
		var recordingStarter showroom.RecordingStarter
		if cfg.ShowroomRecorder != nil {
			coordinator, coordinatorErr := showroom.NewRecordingCoordinator(ctx, cfg.ShowroomRecorder)
			if coordinatorErr != nil {
				err = coordinatorErr
				break
			}
			recordingStarter = coordinator
			cleanups = append(cleanups, coordinator.Close)
		}
		collector, err = showroom.NewCollector(showroom.Config{RoomID: firstNonEmpty(source.RoomID, accountID), StatusURL: source.StatusURL, StatusPath: source.StatusPath, HTTPClient: httpClient, MinInterval: cfg.Config.CollectorRequestMinInterval, TargetURL: source.TargetURL, Recorder: recordingStarter})
	case "tiktoklive":
		sessionPath := filepath.Join(filepath.Dir(cfg.Config.CollectorStateFile), "tiktoklive-"+safeStateName(accountID)+"-sessions.json")
		sessionPath, err = absoluteConfiguredPath(sessionPath)
		if err != nil {
			break
		}
		sessionStore, sessionErr := tiktoklive.NewSessionStore(tiktoklive.SessionStoreConfig{Path: sessionPath, MediaRoot: mediaRoot})
		if sessionErr != nil {
			err = sessionErr
			break
		}
		completion := func(completeCtx context.Context, post core.CollectedPost) (string, error) {
			if err := handler.Handle(completeCtx, post, false); err != nil {
				return "", err
			}
			record, found, getErr := archive.Get(post.ExternalKey())
			if getErr != nil {
				return "", getErr
			}
			if !found || strings.TrimSpace(record.TaskID) == "" {
				return "", errors.New("TikTok Live completed recording task was not persisted")
			}
			return record.TaskID, nil
		}
		coordinator, coordinatorErr := tiktoklive.NewRecordingCoordinator(ctx, sessionStore, tiktoklive.FFmpegRecorder{FFmpegPath: cfg.Config.FFmpegPath, SegmentDuration: 10 * time.Minute}, completion)
		if coordinatorErr != nil {
			err = coordinatorErr
			break
		}
		coordinator.ResumeCompleted()
		cleanups = append(cleanups, coordinator.Close)
		collector, err = tiktoklive.NewCollector(tiktoklive.CollectorConfig{AccountID: accountID, RoomID: source.RoomID, StatusURL: source.StatusURL, StatusPath: source.StatusPath, HTTPClient: httpClient, SessionController: coordinator})
	default:
		err = fmt.Errorf("unsupported native collector platform %q", platform)
	}
	if err != nil {
		cleanup()
		return nil, sourceSchedule{}, nil, err
	}
	return collector, sourceSchedule{interval: interval, jitter: jitter}, cleanup, nil
}

func buildLINK(ctx context.Context, cfg Config, source config.CollectorSourceConfig, client *http.Client, platform string) (core.Collector, error) {
	service := melink.NormalizeService(platform)
	protoVersion, err := melink.NormalizeProtocolVersion(source.ProtocolVersion)
	if err != nil {
		return nil, err
	}
	if protoVersion == melink.V2ProtocolVersion {
		return buildLINKV2(ctx, cfg, source, client, service)
	}
	devicePath := source.DeviceStateFile
	if devicePath == "" {
		devicePath = filepath.Join(cfg.Config.StateDir, service+"-"+strings.ToLower(source.AccountID)+"-device.json")
	}
	devicePath, err = absoluteConfiguredPath(devicePath)
	if err != nil {
		return nil, err
	}
	deviceUUID, err := melink.EnsureDeviceUUID(devicePath)
	if err != nil {
		return nil, err
	}
	accessRef := source.AccessTokenRef
	if strings.TrimSpace(accessRef) == "" {
		accessRef = source.CredentialRef
	}
	accessToken, err := resolveSecret(ctx, cfg.CredentialResolver, accessRef)
	if err != nil {
		return nil, err
	}
	refreshToken, err := resolveSecret(ctx, cfg.CredentialResolver, source.RefreshTokenRef)
	if err != nil {
		return nil, err
	}
	username, err := resolveSecret(ctx, cfg.CredentialResolver, source.UsernameRef)
	if err != nil {
		return nil, err
	}
	password, err := resolveSecret(ctx, cfg.CredentialResolver, source.PasswordRef)
	if err != nil {
		return nil, err
	}
	verificationKey, err := resolveSecret(ctx, cfg.CredentialResolver, source.RequestVerificationKeyRef)
	if err != nil {
		return nil, err
	}
	var tokenStore *melink.FileTokenStore
	if source.TokenCacheFile != "" {
		tokenPath, pathErr := absoluteConfiguredPath(source.TokenCacheFile)
		if pathErr != nil {
			return nil, pathErr
		}
		tokenStore, err = melink.NewFileTokenStore(tokenPath)
		if err != nil {
			return nil, err
		}
		if cached, found, loadErr := tokenStore.Load(); loadErr != nil {
			return nil, loadErr
		} else if found {
			accessToken, refreshToken = mergeCachedLINKTokens(accessToken, refreshToken, cached, true)
		}
	}
	var saveTokens melink.TokenSaver
	if tokenStore != nil {
		saveTokens = tokenStore.Save
	}
	apiBaseURL := source.APIBaseURL
	if strings.TrimSpace(apiBaseURL) == "" {
		apiBaseURL = source.BaseURL
	}
	// Source jitter schedules the next polling cycle. Per-request pacing remains
	// bounded by CollectorRequestMinInterval so a history replay can progress.
	melinkClient, err := melink.NewClient(melink.Config{Service: service, APIBaseURL: apiBaseURL, AuthBaseURL: source.AuthBaseURL, LoginPath: source.LoginPath, RefreshPath: source.RefreshPath, TalkRoomPath: source.TalkRoomPath, ChatPathTemplate: source.ChatPathTemplate, UserAgent: source.UserAgent, HTTPClient: client, AccessToken: accessToken, RefreshToken: refreshToken, Username: username, Password: password, DeviceUUID: deviceUUID, RequestVerificationKey: verificationKey, ArtistGroupUUID: source.ArtistGroupUUID, MinInterval: cfg.Config.CollectorRequestMinInterval, Jitter: 0, SaveTokens: saveTokens})
	if err != nil {
		return nil, err
	}
	return melink.NewCollector(melink.CollectorConfig{Platform: service, AccountID: source.AccountID, Client: melinkClient, RoomIDs: source.RoomIDs, PageSize: source.FetchLimit})
}

func buildLINKV2(ctx context.Context, cfg Config, source config.CollectorSourceConfig, client *http.Client, service string) (core.Collector, error) {
	tenant, err := melink.TenantForService(service)
	if err != nil {
		return nil, err
	}
	sessionPath := strings.TrimSpace(source.SessionStateFile)
	if sessionPath == "" && strings.TrimSpace(cfg.Config.StateDir) != "" {
		sessionPath = filepath.Join(cfg.Config.StateDir, service+"-"+strings.ToLower(strings.TrimSpace(source.AccountID))+"-v2-session.json")
	}
	sessionPath, err = absoluteConfiguredPath(sessionPath)
	if err != nil {
		return nil, err
	}
	sessionStore, err := melink.NewFileV2SessionStore(sessionPath, tenant.Slug)
	if err != nil {
		return nil, err
	}
	// Reuse existing VPS account credentials (username_ref/password_ref) only for
	// initial LOGGED_OUT v2 login. Never feed legacy v1 tokens into v2.
	username, err := resolveSecret(ctx, cfg.CredentialResolver, source.UsernameRef)
	if err != nil {
		return nil, err
	}
	password, err := resolveSecret(ctx, cfg.CredentialResolver, source.PasswordRef)
	if err != nil {
		return nil, err
	}
	gatewayURL := melink.DefaultV2GatewayURL
	if configured := strings.TrimSpace(source.APIBaseURL); configured != "" && !isLegacyLINKV1URL(configured) {
		gatewayURL = configured
	} else if configured := strings.TrimSpace(source.BaseURL); configured != "" && !isLegacyLINKV1URL(configured) {
		gatewayURL = configured
	}
	v2Client, err := melink.NewV2Client(melink.V2ClientConfig{
		TenantSlug:   tenant.Slug,
		GatewayURL:   gatewayURL,
		Profile:      melink.V2ProfileAndroid,
		HTTPClient:   client,
		SessionStore: sessionStore,
		Username:     username,
		Password:     password,
		MinInterval:  cfg.Config.CollectorRequestMinInterval,
		Jitter:       0,
	})
	if err != nil {
		return nil, err
	}
	return melink.NewV2Collector(melink.V2CollectorConfig{
		Platform:  service,
		AccountID: source.AccountID,
		Client:    v2Client,
		RoomIDs:   source.RoomIDs,
		PageSize:  source.FetchLimit,
	})
}

func isLegacyLINKV1URL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return (strings.HasPrefix(host, "v3.api.") && strings.HasSuffix(host, ".link.cosm.jp")) ||
		host == "v3.api.link.cosm.jp"
}

func mergeCachedLINKTokens(accessToken, refreshToken string, cached melink.TokenPair, found bool) (string, string) {
	if !found {
		return accessToken, refreshToken
	}
	accessToken = cached.AccessToken
	if strings.TrimSpace(cached.RefreshToken) != "" {
		refreshToken = cached.RefreshToken
	}
	return accessToken, refreshToken
}

func validateLINKSourceIsolation(cfg config.Config) error {
	type owner struct {
		key       string
		service   string
		access    string
		refresh   string
		username  string
		password  string
		device    string
		token     string
		sessionV2 string
		verify    string
		artistID  string
		inherited bool
	}
	owners := make([]owner, 0)
	for _, source := range cfg.CollectorSources {
		if !source.Enabled && !source.ManualReplay {
			continue
		}
		source = effectiveLINKSource(cfg, source)
		service := melink.NormalizeService(source.Platform)
		platform := strings.ToLower(strings.TrimSpace(source.Platform))
		if platform != melink.ServiceMELink && platform != melink.ServiceJOYLink && platform != melink.ServiceLOVELink {
			continue
		}
		account := strings.ToLower(strings.TrimSpace(source.AccountID))
		if account == "" {
			return errors.New("LINK source account_id is required")
		}
		protoVersion, pvErr := melink.NormalizeProtocolVersion(source.ProtocolVersion)
		if pvErr != nil {
			return fmt.Errorf("%s: %w", service+":"+account, pvErr)
		}
		if protoVersion == melink.V2ProtocolVersion {
			if _, tenantErr := melink.TenantForService(service); tenantErr != nil {
				return fmt.Errorf("%s: %w", service+":"+account, tenantErr)
			}
			sessionV2 := strings.TrimSpace(source.SessionStateFile)
			if sessionV2 == "" && strings.TrimSpace(cfg.StateDir) != "" {
				sessionV2 = filepath.Join(cfg.StateDir, service+"-"+account+"-v2-session.json")
			}
			if abs, err := absoluteConfiguredPath(sessionV2); err == nil {
				sessionV2 = strings.ToLower(abs)
			}
			current := owner{key: service + ":" + account, service: service, sessionV2: sessionV2}
			for _, previous := range owners {
				if current.key == previous.key {
					return fmt.Errorf("duplicate LINK source %s", current.key)
				}
				if current.sessionV2 != "" && current.sessionV2 == previous.sessionV2 {
					return fmt.Errorf("LINK sources must not share session_state_file")
				}
			}
			owners = append(owners, current)
			continue
		}
		if service == melink.ServiceJOYLink {
			if strings.TrimSpace(source.APIBaseURL) == "" && strings.TrimSpace(source.BaseURL) == "" {
				return fmt.Errorf("%s must configure its own api_base_url", service+":"+account)
			}
			if strings.TrimSpace(source.AuthBaseURL) == "" {
				return fmt.Errorf("%s must configure its own auth_base_url", service+":"+account)
			}
			if strings.TrimSpace(source.RefreshPath) == "" {
				return fmt.Errorf("%s must configure its own refresh_path", service+":"+account)
			}
			if strings.TrimSpace(source.TalkRoomPath) == "" || strings.TrimSpace(source.ChatPathTemplate) == "" {
				return fmt.Errorf("%s must configure its own talk_room_path and chat_path_template", service+":"+account)
			}
			if strings.TrimSpace(source.UserAgent) == "" {
				return fmt.Errorf("%s must configure its own user_agent", service+":"+account)
			}
		}
		access := strings.TrimSpace(source.AccessTokenRef)
		if access == "" {
			access = strings.TrimSpace(source.CredentialRef)
		}
		hasTokenCache := strings.TrimSpace(source.TokenCacheFile) != ""
		hasLoginCredentials := strings.TrimSpace(source.UsernameRef) != "" && strings.TrimSpace(source.PasswordRef) != ""
		if access == "" && !hasTokenCache && !hasLoginCredentials {
			return fmt.Errorf("%s must configure its own access token credential ref", service+":"+account)
		}
		if strings.TrimSpace(source.RefreshTokenRef) == "" && !hasTokenCache && !hasLoginCredentials {
			return fmt.Errorf("%s must configure its own refresh token credential ref", service+":"+account)
		}
		if strings.TrimSpace(source.ArtistGroupUUID) == "" {
			return fmt.Errorf("%s must configure its own artist_group_uuid", service+":"+account)
		}
		device := strings.TrimSpace(source.DeviceStateFile)
		if device == "" {
			device = filepath.Join(cfg.StateDir, service+"-"+account+"-device.json")
		}
		if abs, err := absoluteConfiguredPath(device); err == nil {
			device = strings.ToLower(abs)
		}
		token := strings.TrimSpace(source.TokenCacheFile)
		if token != "" {
			if abs, err := absoluteConfiguredPath(token); err == nil {
				token = strings.ToLower(abs)
			}
		}
		current := owner{key: service + ":" + account, service: service, access: access, refresh: strings.TrimSpace(source.RefreshTokenRef), device: device, token: token, verify: strings.TrimSpace(source.RequestVerificationKeyRef), artistID: strings.TrimSpace(source.ArtistGroupUUID), inherited: source.InheritMELinkCredentials}
		current.username = strings.TrimSpace(source.UsernameRef)
		current.password = strings.TrimSpace(source.PasswordRef)
		for _, previous := range owners {
			if current.key == previous.key {
				return fmt.Errorf("duplicate LINK source %s", current.key)
			}
			// ME LINK and JOY LINK are separate applications. Only reject identity/
			// state reuse across those app boundaries. Multiple sources within the
			// same app may legitimately share an authenticated app session.
			if current.service != previous.service {
				sharedMELinkLogin := (current.service == melink.ServiceJOYLink && current.inherited && previous.service == melink.ServiceMELink) || (previous.service == melink.ServiceJOYLink && previous.inherited && current.service == melink.ServiceMELink)
				if current.device != "" && current.device == previous.device {
					return fmt.Errorf("ME LINK and JOY LINK must not share device_state_file")
				}
				if current.token != "" && current.token == previous.token {
					return fmt.Errorf("ME LINK and JOY LINK must not share token_cache_file")
				}
				if current.access != "" && current.access == previous.access {
					return fmt.Errorf("ME LINK and JOY LINK must not share access token credential refs")
				}
				if current.refresh != "" && current.refresh == previous.refresh {
					return fmt.Errorf("ME LINK and JOY LINK must not share refresh token credential refs")
				}
				if !sharedMELinkLogin && current.username != "" && current.username == previous.username {
					return fmt.Errorf("ME LINK and JOY LINK must not share username credential refs")
				}
				if !sharedMELinkLogin && current.password != "" && current.password == previous.password {
					return fmt.Errorf("ME LINK and JOY LINK must not share password credential refs")
				}
				if current.artistID != "" && current.artistID == previous.artistID {
					return fmt.Errorf("ME LINK and JOY LINK must not share artist_group_uuid")
				}
				if current.verify != "" && current.verify == previous.verify {
					return fmt.Errorf("ME LINK and JOY LINK must not share request verification credential refs")
				}
			}
		}
		owners = append(owners, current)
	}
	return nil
}

// effectiveLINKSource lets JOY LINK reuse the ME LINK login account while
// keeping its app-specific API, device, token cache, session tokens, and
// verification key independent.
func effectiveLINKSource(cfg config.Config, source config.CollectorSourceConfig) config.CollectorSourceConfig {
	if !strings.EqualFold(strings.TrimSpace(source.Platform), melink.ServiceJOYLink) {
		return source
	}
	if strings.TrimSpace(source.TokenCacheFile) == "" {
		account := strings.ToLower(strings.TrimSpace(source.AccountID))
		stateDir := strings.TrimSpace(cfg.StateDir)
		if account != "" && stateDir != "" {
			source.TokenCacheFile = filepath.Join(stateDir, melink.ServiceJOYLink+"-"+account+"-token.json")
		}
	}
	if !source.InheritMELinkCredentials {
		return source
	}
	var melinkSource *config.CollectorSourceConfig
	for index := range cfg.CollectorSources {
		candidate := &cfg.CollectorSources[index]
		if strings.EqualFold(strings.TrimSpace(candidate.Platform), melink.ServiceMELink) && (candidate.Enabled || candidate.ManualReplay) {
			melinkSource = candidate
			break
		}
	}
	if melinkSource == nil {
		return source
	}
	// The account is shared, but an authenticated JOY session is not. Never
	// inherit ME access/refresh token refs or the ME credential-ref fallback.
	if strings.TrimSpace(source.UsernameRef) == "" {
		source.UsernameRef = melinkSource.UsernameRef
	}
	if strings.TrimSpace(source.PasswordRef) == "" {
		source.PasswordRef = melinkSource.PasswordRef
	}
	return source
}

func resolveSecret(ctx context.Context, resolver *credentials.Resolver, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if resolver == nil {
		return "", errors.New("credential resolver is required")
	}
	value, err := resolver.Resolve(ctx, raw)
	if err != nil {
		return "", errors.New("resolve collector credential")
	}
	return strings.TrimSpace(string(value)), nil
}

func resolveSourceCookieFile(ctx context.Context, cfg Config, platform, raw string) (string, func(), error) {
	raw = strings.TrimSpace(raw)
	if platform == "tiktok" {
		if filepath.IsAbs(raw) {
			return filepath.Clean(raw), nil, nil
		}
		if raw == "" && strings.TrimSpace(cfg.Config.TikTokCookies) != "" {
			path, err := absoluteConfiguredPath(cfg.Config.TikTokCookies)
			return path, nil, err
		}
	}
	return resolveCookieFile(ctx, cfg.CredentialResolver, raw)
}

func resolveCookieFile(ctx context.Context, resolver *credentials.Resolver, raw string) (string, func(), error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, nil
	}
	if filepath.IsAbs(raw) {
		if _, err := os.Stat(raw); err != nil {
			return "", nil, errors.New("collector cookie file is unavailable")
		}
		return filepath.Clean(raw), func() {}, nil
	}
	if resolver == nil {
		return "", nil, errors.New("credential resolver is required for collector cookie")
	}
	path, cleanup, err := resolver.Materialize(ctx, raw, ".cookie.txt")
	if err != nil {
		return "", nil, errors.New("materialize collector cookie")
	}
	return path, cleanup, nil
}

func absoluteConfiguredPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("collector path is required")
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		return "", errors.New("resolve collector path")
	}
	return filepath.Clean(path), nil
}

func safeStateName(value string) string {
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

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

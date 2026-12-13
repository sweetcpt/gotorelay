// mcp-e2e is an isolated synthetic business-data fixture. It never starts a
// collector, worker, downloader, or delivery runtime and accepts no config path.
package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpapi"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"

	mediaio "gotobot/internal/media"
)

const auth = "fixture-auth-only-not-production-0123456789"
const key = "fixture-signing-only-not-production-9876543210"
const secret = "fixture-secret-marker"

func must[T any](v T, err error) T { check(err); return v }
func check(err error) {
	if err != nil {
		panic(err)
	}
}
func write(path string, v any) {
	check(os.MkdirAll(filepath.Dir(path), 0700))
	b := must(json.Marshal(v))
	check(os.WriteFile(path, b, 0600))
}

type offlineCollector struct{}

func (offlineCollector) SourceKey() string { return "x:demo_public" }
func (offlineCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	panic("unexpected collector execution")
}

type offlineDelivery struct{}

func (offlineDelivery) DeliverReplay(context.Context, tasks.Target, string, string, []string) error {
	panic("unexpected replay delivery")
}

func main() {
	actionMode, diagnosticMode, pythonMode := false, false, false
	for _, arg := range os.Args[1:] {
		switch arg {
		case "--actions":
			actionMode = true
		case "--diagnostics":
			diagnosticMode = true
		case "--python-owner":
			actionMode = true
			pythonMode = true
		default:
			panic("unknown fixture argument: " + arg)
		}
	}
	root := must(os.MkdirTemp("", "gotorelay-mcp-e2e-"))
	defer os.RemoveAll(root)
	p := func(name string) string { return filepath.Join(root, name) }
	now := time.Now().UTC().Truncate(time.Second)
	ledger := must(tasks.NewLedger(p("ledger.json")))
	store := must(ops.NewStore(p("events.jsonl"), 100))
	manager := must(ops.NewManager(p("targets.json"), p("routes.json"), p("audit.json")))
	target := must(manager.CreateTarget(ops.Target{ID: "fixture-target", DisplayName: "Fixture Channel", Kind: tasks.PeerChannel, TelegramID: -100123456789, Enabled: true}))
	_ = must(manager.CreateRoute(ops.RouteRule{ID: "fixture-route", Name: "Fixture Route", Priority: 1, Enabled: true, Match: tasks.RouteSource{Site: "x", Account: "demo_public"}, Destinations: []ops.RouteDestination{{TargetID: target.ID, Required: true}}}))
	check(manager.AddAudit("fixture", "fixture", secret))
	manager.SetUploadPriority([]tasks.Platform{tasks.PlatformTelegram, tasks.PlatformBilibili})
	media := p(secret + ".mp4")
	check(os.WriteFile(media, []byte("synthetic-media"), 0600))
	addTask := func(id string, at time.Time, failed bool) {
		t := tasks.Task{ID: id, Kind: tasks.KindForward, Target: tasks.Target{Kind: tasks.PeerChannel, ID: -100123456789}, Source: tasks.RouteSource{Site: "x", Account: "demo_public", ContentID: id}, CreatedAt: at, UpdatedAt: at}
		r := tasks.RecordForTask(t, "fixture", true)
		if actionMode {
			r.Queue.State = tasks.QueueBlocked
			if failed {
				r.Queue.State = tasks.QueueCompleted
			}
		}
		if failed {
			r.Status = tasks.StatusFailed
			r.Task.Status = tasks.StatusFailed
			r.Error = secret
			r.Deliveries = []tasks.Delivery{
				{TargetID: target.ID, DisplayName: "Fixture Channel", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryDone, ExternalID: "fixture-receipt", Attempts: 1, UpdatedAt: at},
				{TargetID: "fixture-bili", DisplayName: "Fixture Bili", Platform: tasks.PlatformBilibili, Required: true, Status: tasks.DeliveryUncertain, Error: secret, Attempts: 1, UpdatedAt: at},
				{TargetID: "fixture-acfun", DisplayName: "Fixture AcFun", Platform: tasks.PlatformAcfun, Status: tasks.DeliveryFailed, Error: secret, Attempts: 1, UpdatedAt: at},
			}
			if actionMode {
				r.Deliveries[2].TargetID = "fixture-retry-target"
				r.Deliveries[2].Platform = tasks.PlatformTelegram
				r.Deliveries[2].Target = tasks.Target{Kind: tasks.PeerChannel, ID: -100123456780}
				r.Deliveries[2].DisplayName = "Fixture Retry"
			}
			r.Task.Deliveries = r.Deliveries
			r.ArtifactPaths = []string{media}
			r.Artifacts = []tasks.ArtifactRef{{ID: "fixture-artifact", Path: media, Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactRetained, SizeBytes: 15, Media: tasks.MediaInfo{Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Duration: 12.5, Width: 1920, Height: 1080}, DeletePolicy: tasks.DeleteAfterRetention, CreatedAt: at, UpdatedAt: at}}
		}
		if id == "fixture-z-history" {
			r.Deliveries = r.Deliveries[2:]
			r.Task.Deliveries = r.Deliveries
			r.ArtifactPaths = nil
			r.Artifacts = nil
		}
		_, _, e := ledger.CreateOrGet(r)
		check(e)
	}
	addTask("fixture-001", now.Add(-time.Hour), true)
	if actionMode {
		addTask("fixture-redeliver", now.Add(-3*time.Hour), true)
		addTask("fixture-z-history", now.Add(-4*time.Hour), true)
	}
	addTask("fixture-002", now.Add(-2*time.Hour), false)
	rec := tasks.NewRecordingRecord(tasks.RecordingInput{ID: "fixture-recording", RoomKey: "fixture_room", RoomName: "Fixture Room", GroupName: "Fixture Group", RecordedAt: now.Add(-3 * time.Hour)})
	if actionMode {
		rec.Queue.State = tasks.QueueBlocked
	}
	_, _, recErr := ledger.CreateOrGet(rec)
	check(recErr)
	check(store.Add(ops.Event{At: now, Source: "x", Subject: "fixture-001", Stage: "delivery", Status: "failed", Platform: "telegram", Message: secret}))
	d := ops.NewDashboard(store, "fixture-legacy-token")
	d.SetAdmin(manager, ledger, nil)
	d.SetDiskProbePath(root)
	accounts := must(ops.NewAccountStoreWithCredentials(p("accounts.json"), p("credentials")))
	check(accounts.UpsertAccount(ops.Account{ID: "fixture-upload", Platform: ops.PlatformBilibili, DisplayName: "Fixture Upload", Purpose: ops.AccountPurposeUpload, Enabled: true, Status: ops.AccountReady}))
	check(accounts.UpsertTelegramTarget(ops.TelegramTarget{ID: target.ID, ChatID: -100123456789, DisplayName: "Fixture Channel", Enabled: true, Verification: ops.TargetVerified}))
	d.SetAccountStore(accounts)
	manager.SetRoomRules(accounts)
	nSource := 0
	registry := ops.NewSourceRegistry(ops.RegistryOptions{Path: p("sources.json"), IDGenerator: func() string { nSource++; return fmt.Sprintf("fixture-source-%d", nSource) }})
	source := must(registry.Create(ops.Source{Platform: "x", AccountID: "demo_public", TargetURL: "https://x.com/demo_public", DisplayName: "Fixture X", Enabled: true}))
	_ = must(registry.SetState(source.ID, ops.SourceStateApplied))
	d.SetSourceRegistry(registry)
	if actionMode {
		must(registry.Create(ops.Source{Platform: "instagram", AccountID: "other_public", TargetURL: "https://www.instagram.com/other_public/", DisplayName: "Other Source", Enabled: true}))
		must(manager.CreateRoute(ops.RouteRule{ID: "fixture-tiktok-route", Name: "Fixture TikTok", Priority: 2, Enabled: true, Match: tasks.RouteSource{Site: "tiktok"}, Destinations: []ops.RouteDestination{{TargetID: target.ID, Required: true}}}))
	}
	y := p("monitor.yaml")
	xEnabled := "true"
	if actionMode {
		xEnabled = "false"
	}
	check(os.WriteFile(y, []byte("x:\n  enabled: "+xEnabled+"\n  fetch_limit: 5\n  cooldown_minutes: 17\n  accounts: []\ninstagram:\n  enabled: true\n  accounts: []\nyoutube:\n  enabled: true\n  accounts: []\npeople: []\ntargets: []\n"), 0600))
	people := must(ops.NewSourcesTargetsStore(y))
	person := must(people.UpsertPerson(ops.Person{ID: "fixture-person", DisplayName: "Fixture Person", Enabled: true, Bindings: []ops.PersonSourceBinding{{SourceID: source.ID, Platform: "x", AccountID: "demo_public", Handle: "demo_public", DisplayName: "Fixture X", Enabled: true}}}))
	d.SetSourcesTargetsStore(people)
	d.SetSourcesXStore(must(ops.NewSourcesStoreForPlatform(y, "x")))
	d.SetSourcesInstagramStore(must(ops.NewSourcesStoreForPlatform(y, "instagram")))
	d.SetSourcesYoutubeStore(must(ops.NewSourcesStoreForPlatform(y, "youtube")))
	check(accounts.UpsertRoomRule(ops.RoomDeliveryRule{RoomKey: "demo_public", SourcePlatform: ops.PlatformX, PersonID: person.ID, SourceDisplayName: "Fixture X", TelegramEnabled: true, TelegramTargetIDs: []string{target.ID}, BilibiliEnabled: true, BilibiliAccountID: "fixture-upload"}))
	check(accounts.UpsertNotificationRule(ops.NotificationRule{ID: "fixture-notification", Name: "Fixture Notification", Enabled: true, EventTypes: []string{"delivery.failed"}, TargetIDs: []string{target.ID}}))
	check(accounts.RecordFixedUploadFailure("demo_public", ops.PlatformBilibili, "fixture-upload", "upload", "timeout", now))
	state := must(collectors.NewStateStore(p("collector-state.json")))
	check(state.Save(collectors.CollectorState{SourceKey: "x:demo_public", BaselineReady: true, LastSuccessAt: now, LastError: secret}))
	archive := must(collectors.NewArchiveStore(collectors.ArchiveConfig{Path: p("archive.json"), MediaRoot: root}))
	post := collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "x", Account: "demo_public", ContentID: "fixture-001"}, Kind: "post", Text: secret, PublishedAt: now, DiscoveredAt: now}
	a := must(archive.SaveDiscovered(post, nil))
	check(archive.MarkTaskCreated(a.ExternalKey, "fixture-001"))
	d.SetCollectorStores(state, archive)
	if diagnosticMode {
		const pythonOwner = "fixture-python-owner"
		const pythonKey = "fixture-python-hmac-only-not-production-123456789"
		pythonDir := p("python-control")
		check(os.MkdirAll(pythonDir, 0700))
		status := ops.PythonMonitorStatus{Version: 1, Owner: pythonOwner, HeartbeatAt: float64(now.UnixMilli()) / 1000, ConfigRevision: "rev-001", Sources: []ops.PythonMonitorSourceStatus{{Platform: "x", Stream: "post", AccountID: "demo_public", SourceID: source.ID, Running: true, LastState: "running"}}}
		body := must(json.Marshal(status))
		mac := hmac.New(sha256.New, []byte(pythonKey))
		_, _ = mac.Write(body)
		envelope := map[string]string{"payload": base64.RawURLEncoding.EncodeToString(body), "signature": hex.EncodeToString(mac.Sum(nil))}
		write(filepath.Join(pythonDir, "status.json"), envelope)
		control := must(ops.NewPythonMonitorControl(ops.PythonMonitorControlConfig{Enabled: true, Directory: pythonDir, Owner: pythonOwner, HMACKey: pythonKey, HeartbeatTTL: 10 * time.Minute}))
		d.SetMCPPythonControl(control)
	}
	d.SetCollectorRuntime(collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: offlineCollector{}, Interval: time.Hour}))
	cache := must(collectors.NewReplayCacheStore(p("replay-cache.json"), root))
	check(cache.Store(post, nil))
	write(p("replay.json"), map[string]any{"fixture-replay": map[string]any{"id": "fixture-replay", "source_key": "x:demo_public", "room_id": "demo_public", "target_id": target.ID, "status": "completed", "total_seen": 1, "completed": 1, "updated_at": now}})
	d.SetCollectorReplay(must(collectors.NewReplayCoordinator(collectors.ReplayConfig{Path: p("replay.json"), History: cache, Deliverer: offlineDelivery{}, Now: time.Now})))
	write(p("showroom.json"), map[string]any{"schema_version": 1, "updated_at": now.Add(-20 * time.Minute), "today": map[string]any{"date": now.Format("2006-01-02"), "timezone": "Asia/Tokyo", "coverage": "full", "downloaded": 2, "failed": 1}, "rooms": []any{map[string]any{"room_key": "fixture_room", "display_name": "Fixture Room", "state": "recording", "last_result": "success", "last_download_at": now, "downloads": []any{map[string]any{"finished_at": now, "result": "success"}}, "events": []any{map[string]any{"at": now, "kind": "recording"}}}}})
	write(p("showroom-delivery.json"), map[string]any{"version": 1, "updated_at": now, "items": []any{map[string]any{"file_name": secret + ".mp4", "recorded_at": now, "current_stage": "openlist", "bilibili": map[string]any{"status": "success"}, "telegram": map[string]any{"status": "uploading", "completed_parts": 1, "total_parts": 3}, "openlist": map[string]any{"status": "blocked", "error_code": "timeout"}}}})
	write(p("recorder.json"), map[string]any{"rooms": []string{"fixture_room"}, "bilibili": map[string]any{"enabled": true, "rooms": []string{"fixture_room"}}})
	d.SetShowroomReader(ops.NewShowroomReader(p("showroom.json"), time.Now))
	d.SetShowroomDeliveryReader(ops.NewShowroomDeliveryReader(p("showroom-delivery.json"), time.Now))
	d.SetShowroomBilibiliStore(must(ops.NewShowroomBilibiliStore(p("recorder.json"))))
	streamURL := "https://example.invalid/" + secret
	if actionMode {
		streamURL = "https://www.showroom-live.com/r/fixture_room"
	}
	write(p("streamlink.json"), ops.StreamlinkConfig{SchemaVersion: 1, Enabled: true, PollIntervalSeconds: 60, MaxConcurrent: 1, Targets: map[string]ops.StreamlinkTarget{"fixture-stream": {ID: "fixture-stream", DisplayName: "Fixture Stream", URL: streamURL, Quality: "best", Enabled: true}}})
	write(p("streamlink-status.json"), ops.StreamlinkStatus{Version: 1, UpdatedAt: now, Targets: map[string]ops.StreamlinkTargetStatus{"fixture-stream": {TargetID: "fixture-stream", State: "recording", PID: 1234, StartedAt: now, LastError: secret}}})
	d.SetStreamlinkTargetStore(must(ops.NewStreamlinkTargetStore(p("streamlink.json"), p("streamlink-status.json"))))
	write(p("qq/config.json"), map[string]any{"enabled": true, "app_id": "fixture-app", "secret": secret, "target_group_number": "123456789", "group": secret, "rooms": map[string][]string{"joylink": {"42"}}})
	write(p("qq/gateway-status.json"), map[string]any{"connected": true, "heartbeat_ack_at": now, "active_allowed": true})
	d.SetQQLinkSettingsStore(must(ops.NewQQLinkSettingsStore(p("qq/config.json"), true)))
	pc := must(ops.NewP3ConfigStore(p("p3.json")))
	check(pc.UpsertAccount(ops.P3Account{ID: "fixture-p3", DisplayName: "Fixture P3", Enabled: true, Status: ops.P3AccountWaiting}))
	check(pc.SetGlobal(ops.P3RouteConfig{Mode: "serial", BilibiliEnabled: true, BilibiliAccounts: []string{"fixture-p3"}, TelegramRequired: true}))
	d.SetP3Config(pc)
	check(os.MkdirAll(p("ig"), 0700))
	check(os.WriteFile(p("cookies.txt"), []byte("# Netscape HTTP Cookie File\n.example.invalid\tTRUE\t/\tFALSE\t0\tfixture\t"+secret+"\n"), 0600))
	cm := must(ops.NewCookieManager(ops.CookieManagerConfig{GeneralCookies: p("cookies.txt"), InstagramCookiesDir: p("ig"), InstagramPoolActive: true}))
	cm.SetCookiePool(must(cookiepool.New(p("cookie-usage.json"), []cookiepool.Scope{{ID: "download.x", Label: "Fixture Download", Domains: []string{"x.com"}}}, cm.CookieFiles)))
	d.SetCookieManager(cm)
	d.SetInstagramCookieStore(must(ops.NewInstagramCookieStore(p("ig"))))
	d.SetY2ACookieUI(ops.NewY2ACookieUI("", "", p("y2a")))
	var boundary *fixtureBoundary
	var actions *mcpaction.Service
	provider := must(mcpapi.NewBusinessProvider(ledger, d, auth, key, "fixture-owner", "fixture-node"))
	if actionMode {
		b, a, grants, stop := wireActions(root, d, manager, ledger, registry, source, state, archive)
		defer stop()
		boundary = b
		if pythonMode {
			var stopPython func()
			grants, stopPython = wirePythonFixture(root, d, registry, a, provider, grants)
			defer stopPython()
		}
		actions = must(provider.OpenActions(a, mcpaction.Config{Path: p("operations.json"), Owner: "fixture-owner", Node: "fixture-node", Identity: "fixture-operator", Scopes: []string{mcpaction.ScopeTask, mcpaction.ScopeResolve, mcpaction.ScopeRedeliver, mcpaction.ScopeMonitor, mcpaction.ScopeRecording, mcpaction.ScopeConfig, mcpaction.ScopeProbe, mcpaction.ScopeOperations}, Grants: grants, Now: b.now}, key, writeToken))
		defer actions.Close()
	}
	mk := func(scopes []string) *httptest.Server {
		cfg := mcpapi.Config{Token: auth, AllowedScopes: scopes, Provider: provider, Owner: "fixture-owner", Node: "fixture-node", RatePerSecond: 1000, Burst: 1000}
		if actions != nil && len(scopes) > 1 {
			cfg.Actions = actions
			cfg.WriteToken = writeToken
			cfg.ApprovalToken = approvalToken
		}
		return httptest.NewServer(must(mcpapi.New(cfg)).Handler())
	}
	fullScopes := []string{mcpapi.ScopeStatus, mcpapi.ScopeTasks, mcpapi.ScopeMonitor, mcpapi.ScopeRecording, mcpapi.ScopeSensitive, mcpapi.ScopeConfig, mcpapi.ScopeAudit}
	if diagnosticMode {
		fullScopes = append(fullScopes, mcpapi.ScopeDiagnostics, mcpapi.ScopeRelease)
	}
	srv := mk(fullScopes)
	defer srv.Close()
	restricted := mk([]string{mcpapi.ScopeStatus})
	defer restricted.Close()
	fmt.Println(srv.URL + " " + restricted.URL)
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		switch scan.Text() {
		case "cancel-next-download":
			if !diagnosticMode || boundary == nil {
				panic("diagnostic action fixture required")
			}
			boundary.cancelNextDownload.Store(true)
			fmt.Println("ok")
		case "fault-counts":
			if !diagnosticMode || boundary == nil {
				panic("diagnostic action fixture required")
			}
			fmt.Printf("%d %d\n", boundary.downloads.Load(), boundary.mediaSends.Load())
		case "fault-ledger":
			if !diagnosticMode || boundary == nil {
				panic("diagnostic action fixture required")
			}
			id, _ := boundary.interruptedTaskID.Load().(string)
			record, ok := ledger.Get(id)
			if !ok || !record.FailedBeforeDelivery() || record.Queue.State != tasks.QueueCompleted {
				panic("interruption fixture has not settled")
			}
			// Export only the synthetic fault record, for readback by the
			// separately built candidate. No production configuration is read.
			fmt.Println(string(must(json.Marshal([]tasks.Record{record}))))
		case "counts":
			if boundary == nil {
				panic("action fixture required")
			}
			fmt.Println(boundary.counts())
		case "cooldown", "clear-cooldown":
			if boundary == nil {
				panic("action fixture required")
			}
			st, ok, e := state.Load("x:demo_public")
			check(e)
			if !ok {
				panic("missing collector fixture state")
			}
			st.NextAllowedAt = time.Time{}
			if scan.Text() == "cooldown" {
				st.NextAllowedAt = time.Now().Add(time.Hour)
			}
			check(state.Save(st))
			fmt.Println("ok")
		case "advance":
			if boundary == nil {
				panic("action fixture required")
			}
			boundary.clock.Add(int64(31 * time.Minute))
			fmt.Println("ok")
		case "snapshot":
			h := sha256.New()
			check(filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !e.IsDir() && filepath.Ext(path) != ".lock" {
					file, err := os.Open(path)
					if err != nil {
						return err
					}
					fmt.Fprint(h, path)
					_, err = mediaio.CopyStream(context.Background(), h, file)
					_ = file.Close()
					return err
				}
				return nil
			}))
			fmt.Printf("%x\n", h.Sum(nil))
		case "mutate":
			addTask("fixture-003", time.Now().UTC(), false)
			check(state.Save(collectors.CollectorState{SourceKey: "x:demo_public", BaselineReady: false, LastError: secret}))
			fmt.Println("ok")
		case "quit":
			return
		default:
			panic("unknown fixture command")
		}
	}
}

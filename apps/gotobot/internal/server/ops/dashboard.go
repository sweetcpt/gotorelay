package ops

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gotobot/internal/collector"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

const (
	csrfCookieName = "ops_csrf"
	csrfLifetime   = 12 * time.Hour
	maxCSRFTokens  = 1024
)

// TaskRetryer is shared by the existing API and the operations dashboard.
type TaskRetryer interface {
	Retry(context.Context, tasks.Task) error
}

// TaskCanceler records an operator cancellation. It is a separate interface so
// a dashboard without cancellation support simply answers 503 instead of
// silently pretending the action worked.
type TaskCanceler interface {
	CancelTask(context.Context, string) (tasks.Record, error)
}

// TaskOpenListReconciler settles uncertain OpenList targets from durable,
// per-file verification evidence. It is read-only with respect to remote
// storage and never retries an upload.
type TaskOpenListReconciler interface {
	ReconcileOpenListTaskDelivery(context.Context, string, string) (tasks.Record, error)
}

// OpenListTargetRefresher applies persisted target edits to the running
// uploader without a process restart. Credentials stay in the credential
// resolver; only target metadata crosses this boundary.
type OpenListTargetRefresher interface {
	RefreshOpenListTargets()
}

// TelegramTargetVerifier sends only the short no-media validation message for
// a pending target. It is deliberately separate from media delivery workers.
type TelegramTargetVerifier interface {
	VerifyTelegramTarget(context.Context, TelegramTarget) error
}

// Dashboard hosts the local operations UI and its JSON API. When login
// credentials are configured (SetLoginCredentials) the built-in session login
// is the primary boundary; Nginx Basic Auth is an optional extra layer. Every
// modifying operation is additionally gated by same-origin and CSRF checks.
type Dashboard struct {
	instagramPoolRecovery InstagramPoolRecovery
	mcpShowroomProbe      ShowroomLiveProbe
	mcpAccountProbe       AccountProbe
	mcpPriorityPath       string
	mcpPriorityMu         sync.Mutex
	store                 *Store
	token                 string

	manager                *Manager
	ledger                 *tasks.Ledger
	retryer                TaskRetryer
	canceler               TaskCanceler
	openListReconciler     TaskOpenListReconciler
	openListTargetRefresh  OpenListTargetRefresher
	diskProbePath          string
	p3                     *P3ConfigStore
	showroom               *ShowroomReader
	showroomDelivery       *ShowroomDeliveryReader
	accounts               *AccountStore
	cookieManager          *CookieManager
	y2a                    *Y2ACookieUI
	instagramCookies       *InstagramCookieStore
	verifier               TelegramTargetVerifier
	showroomBilibili       *ShowroomBilibiliStore
	sourcesX               *SourcesXStore
	sourcesInstagram       *SourcesXStore
	sourcesYoutube         *SourcesXStore
	sourcesTargets         *SourcesTargetsStore
	streamlink             *StreamlinkTargetStore
	qqLink                 *QQLinkSettingsStore
	streamlinkProber       StreamlinkProber
	deliveryConfig         *ShowroomDeliveryConfigStore
	sourceIdentityResolver SourceIdentityResolver
	sourceRegistry         *SourceRegistry
	sourceApplyPlanner     *SourceApplyPlanner
	collectorState         *collectors.StateStore
	collectorArchive       *collectors.ArchiveStore
	collectorRuntime       *collectors.Runtime
	collectorReplay        *collectors.ReplayCoordinator
	nativeSourceSeeds      map[string]Source
	nativeYouTubeLive      map[string]bool
	nativeInstagramStreams map[string][]string
	nativeControlAttached  bool

	csrfMu sync.Mutex
	csrf   map[string]time.Time

	loginUser   string
	loginHash   string
	sessionMu   sync.Mutex
	sessions    map[string]time.Time
	loginFailMu sync.Mutex
	loginFails  map[string][]time.Time
	// trustedProxies lists the peers whose X-Real-IP may be believed when
	// rate limiting logins. Loopback is trusted implicitly.
	trustedProxies []*net.IPNet
}

func NewDashboard(store *Store, token string) *Dashboard {
	return &Dashboard{
		store:      store,
		token:      strings.TrimSpace(token),
		csrf:       make(map[string]time.Time),
		sessions:   make(map[string]time.Time),
		loginFails: make(map[string][]time.Time),
	}
}

// SetAdmin wires in P2 state after all stores are initialized during startup.
func (d *Dashboard) SetAdmin(manager *Manager, ledger *tasks.Ledger, retryer TaskRetryer) {
	d.manager = manager
	d.ledger = ledger
	d.retryer = retryer
}

// SetDiskProbePath tells the panel which filesystem to report free space for.
func (d *Dashboard) SetDiskProbePath(path string) {
	d.diskProbePath = strings.TrimSpace(path)
}

// SetTaskCanceler wires the worker's cancellation service into the panel.
func (d *Dashboard) SetTaskCanceler(canceler TaskCanceler) { d.canceler = canceler }

func (d *Dashboard) SetTaskOpenListReconciler(reconciler TaskOpenListReconciler) {
	d.openListReconciler = reconciler
}

func (d *Dashboard) SetOpenListTargetRefresher(refresher OpenListTargetRefresher) {
	d.openListTargetRefresh = refresher
}

func (d *Dashboard) refreshOpenListTargets() {
	if d.openListTargetRefresh != nil {
		d.openListTargetRefresh.RefreshOpenListTargets()
	}
}

func (d *Dashboard) SetP3Config(store *P3ConfigStore) { d.p3 = store }

func (d *Dashboard) SetShowroomReader(reader *ShowroomReader) { d.showroom = reader }

func (d *Dashboard) SetShowroomDeliveryReader(reader *ShowroomDeliveryReader) {
	d.showroomDelivery = reader
}

func (d *Dashboard) SetAccountStore(store *AccountStore) { d.accounts = store }

func (d *Dashboard) SetCookieManager(manager *CookieManager) {
	if manager != nil && d.ledger != nil {
		manager.recentCheckURL = func(platform string) string {
			return recentCookieVideoURL(func(visit func(tasks.Record) bool) error {
				return d.ledger.WalkRecords(context.Background(), visit)
			}, platform)
		}
	}
	d.cookieManager = manager
}

func (d *Dashboard) SetInstagramCookieStore(store *InstagramCookieStore) { d.instagramCookies = store }

func (d *Dashboard) SetCollectorStores(stateStore *collectors.StateStore, archive *collectors.ArchiveStore) {
	d.collectorState = stateStore
	d.collectorArchive = archive
}

func (d *Dashboard) SetCollectorRuntime(runtime *collectors.Runtime) {
	d.collectorRuntime = runtime
}

func (d *Dashboard) SetCollectorReplay(replay *collectors.ReplayCoordinator) {
	d.collectorReplay = replay
}

func (d *Dashboard) SetTelegramTargetVerifier(verifier TelegramTargetVerifier) {
	d.verifier = verifier
}

func (d *Dashboard) SetShowroomBilibiliStore(store *ShowroomBilibiliStore) {
	d.showroomBilibili = store
}

func (d *Dashboard) SetSourcesXStore(store *SourcesXStore) {
	d.sourcesX = store
}

func (d *Dashboard) SetSourcesInstagramStore(store *SourcesXStore) {
	d.sourcesInstagram = store
}

func (d *Dashboard) SetSourcesYoutubeStore(store *SourcesXStore) {
	d.sourcesYoutube = store
}

func (d *Dashboard) SetSourcesTargetsStore(store *SourcesTargetsStore) {
	d.sourcesTargets = store
}

func (d *Dashboard) SetSourceRegistry(registry *SourceRegistry) { d.sourceRegistry = registry }
func (d *Dashboard) SetSourceApplyPlanner(planner *SourceApplyPlanner) {
	d.sourceApplyPlanner = planner
}

func (d *Dashboard) SetStreamlinkTargetStore(store *StreamlinkTargetStore) {
	d.streamlink = store
}

func (d *Dashboard) SetQQLinkSettingsStore(store *QQLinkSettingsStore) {
	d.qqLink = store
}

func (d *Dashboard) SetStreamlinkProber(prober StreamlinkProber) {
	d.streamlinkProber = prober
}

func (d *Dashboard) SetShowroomDeliveryConfigStore(store *ShowroomDeliveryConfigStore) {
	d.deliveryConfig = store
}

func (d *Dashboard) Register(mux *http.ServeMux) {
	mux.HandleFunc("/login", d.loginHandler)
	mux.HandleFunc("/logout", d.logoutHandler)
	mux.HandleFunc("/api/summary", d.summary)
	mux.HandleFunc("/api/events", d.events)
	mux.HandleFunc("/api/showroom/overview", d.showroomOverview)
	mux.HandleFunc("/api/showroom/deliveries", d.showroomDeliveries)
	mux.HandleFunc("/api/", d.adminAPI)
	mux.HandleFunc("/", d.page)
}

func canonicalDashboardPage(path string) bool {
	switch path {
	case "/", "/tasks", "/recordings", "/sources",
		"/sources/showroom", "/sources/x", "/sources/instagram", "/sources/youtube", "/sources/streamlink", "/sources/melink", "/sources/joylink", "/sources/tiktok", "/sources/tiktoklive", "/sources/targets",
		"/people", "/delivery", "/notifications", "/history",
		"/integrations", "/accounts", "/system":
		return true
	}
	return strings.HasPrefix(path, "/people/") && strings.TrimPrefix(path, "/people/") != ""
}

func legacyDashboardRedirect(path string) string {
	switch path {
	case "/showroom", "/monitoring":
		return "/sources/showroom"
	case "/events":
		return "/history"
	case "/targets", "/routes":
		return "/delivery"
	case "/p3":
		return "/integrations"
	default:
		return ""
	}
}

func (d *Dashboard) page(w http.ResponseWriter, r *http.Request) {
	if !d.requireSession(w, r, false) {
		return
	}
	if target := legacyDashboardRedirect(r.URL.Path); target != "" {
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	if !canonicalDashboardPage(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	token, err := d.issueCSRF(w, r)
	if err != nil {
		http.Error(w, "Unable to initialize dashboard session", http.StatusInternalServerError)
		return
	}
	encodedToken, _ := json.Marshal(token)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(dashboardPageStart))
	_, _ = w.Write(encodedToken)
	_, _ = w.Write([]byte(dashboardPageEnd))
}

// Dashboard HTML, CSS, and client-side rendering live in dashboard_ui.go.

func (d *Dashboard) summary(w http.ResponseWriter, r *http.Request) {
	if !d.requireSession(w, r, true) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if d.store == nil {
		writeJSON(w, map[string]int{}, http.StatusOK)
		return
	}
	writeJSON(w, d.store.Summary(), http.StatusOK)
}

// events retains the producer-facing independent event token. It never grants
// access to an administrator write endpoint.
func (d *Dashboard) events(w http.ResponseWriter, r *http.Request) {
	if d.store == nil {
		http.Error(w, "Event store unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		if !d.requireSession(w, r, true) {
			return
		}
		limit := queryLimit(r, 100, 500)
		events := d.store.Events(limit)
		for index := range events {
			events[index].Subject = redactLocalPaths(events[index].Subject)
			events[index].Message = redactLocalPaths(events[index].Message)
			events[index].Media = ""
		}
		writeJSON(w, events, http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if d.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Ops-Token")), []byte(d.token)) != 1 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var event Event
	if err := decodeJSON(w, r, &event); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := d.store.Add(event); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"status": "accepted"}, http.StatusAccepted)
}

func (d *Dashboard) showroomOverview(w http.ResponseWriter, r *http.Request) {
	if !d.requireSession(w, r, true) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if d.showroom == nil {
		writeJSON(w, ShowroomOverview{Status: "unavailable"}, http.StatusOK)
		return
	}
	writeJSON(w, d.showroom.Read(), http.StatusOK)
}

func (d *Dashboard) showroomRoomsConfigAPI(w http.ResponseWriter, r *http.Request) {
	if d.showroomBilibili == nil {
		http.Error(w, "Showroom recorder config is not connected", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		rooms, err := d.showroomBilibili.ReadRecorderRooms()
		if err != nil {
			http.Error(w, "Showroom recorder room config is unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string][]string{"rooms": rooms}, http.StatusOK)
	case http.MethodPost:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request struct {
			RoomKey string `json:"room_key"`
		}
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid Showroom room config request", http.StatusBadRequest)
			return
		}
		result, err := d.showroomBilibili.AddRecorderRoom(request.RoomKey)
		if err != nil {
			http.Error(w, "Showroom recorder room config could not be saved", http.StatusBadRequest)
			return
		}
		status := http.StatusOK
		if result.Added {
			status = http.StatusCreated
		}
		writeJSON(w, result, status)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) showroomDeliveries(w http.ResponseWriter, r *http.Request) {
	if !d.requireSession(w, r, true) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if d.showroomDelivery == nil {
		writeJSON(w, ShowroomDeliveryOverview{Status: "unavailable", Items: []ShowroomDeliveryItem{}}, http.StatusOK)
		return
	}
	writeJSON(w, d.showroomDelivery.Read(), http.StatusOK)
}

func (d *Dashboard) showroomBilibiliAPI(w http.ResponseWriter, r *http.Request) {
	if d.showroomBilibili == nil {
		http.Error(w, "Showroom Bilibili settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		value, err := d.showroomBilibili.Read()
		if err != nil {
			http.Error(w, "Showroom Bilibili settings could not be read", http.StatusBadGateway)
			return
		}
		writeJSON(w, value, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decodeJSON(w, r, &request); err != nil || request.Enabled == nil {
			http.Error(w, "enabled is required", http.StatusBadRequest)
			return
		}
		value, err := d.showroomBilibili.SetEnabled(*request.Enabled)
		if err != nil {
			http.Error(w, "Showroom Bilibili settings could not be saved", http.StatusBadGateway)
			return
		}
		writeJSON(w, value, http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// sourcesXAPI handles GET and PUT for /api/sources/x.
// Read returns configured accounts, fetch limit, polling interval, cooldown and the legacy
// cookie reference. Update atomically rewrites only the X-related keys in
// idol-monitor config.yaml, preserving every unrelated key (tgbot.token,
// instagram, targets, etc).
func (d *Dashboard) sourcesXAPI(w http.ResponseWriter, r *http.Request) {
	if d.sourcesX == nil {
		http.Error(w, "X source settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		value, err := d.sourcesX.Read()
		if err != nil {
			http.Error(w, "X source settings could not be read", http.StatusBadGateway)
			return
		}
		writeJSON(w, value, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request SourcesXRequest
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}
		value, err := d.sourcesX.Update(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, value, http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) sourcesAPI(w http.ResponseWriter, r *http.Request, store *SourcesXStore) {
	if store == nil {
		http.Error(w, "Source settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		value, err := store.Read()
		if err != nil {
			http.Error(w, "Source settings could not be read", http.StatusBadGateway)
			return
		}
		writeJSON(w, value, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request SourcesXRequest
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}
		value, err := store.Update(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, value, http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) streamlinkAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.streamlink == nil {
		http.Error(w, "Streamlink source settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			value, err := d.streamlink.Read()
			if err != nil {
				http.Error(w, "Streamlink settings could not be read", http.StatusBadGateway)
				return
			}
			writeJSON(w, value, http.StatusOK)
		case http.MethodPut:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var request struct {
				Enabled             *bool `json:"enabled"`
				PollIntervalSeconds int   `json:"poll_interval_seconds"`
				MaxConcurrent       int   `json:"max_concurrent"`
			}
			if err := decodeJSON(w, r, &request); err != nil {
				http.Error(w, "Invalid Streamlink settings", http.StatusBadRequest)
				return
			}
			current, err := d.streamlink.Read()
			if err != nil {
				http.Error(w, "Streamlink settings could not be read", http.StatusBadGateway)
				return
			}
			enabled := current.Enabled
			if request.Enabled != nil {
				enabled = *request.Enabled
			}
			previousPlatformEnabled := enabled
			if d.accounts != nil {
				previousPlatformEnabled = d.accounts.PlatformEnabled(PlatformStreamlink)
				if _, err := d.accounts.SetPlatformEnabled(PlatformStreamlink, enabled); err != nil {
					http.Error(w, "Streamlink integration state could not be saved", http.StatusBadGateway)
					return
				}
			}
			value, err := d.streamlink.Update(enabled, request.PollIntervalSeconds, request.MaxConcurrent)
			if err != nil {
				if d.accounts != nil {
					_, _ = d.accounts.SetPlatformEnabled(PlatformStreamlink, previousPlatformEnabled)
				}
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, value, http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if remainder == "targets" {
		switch r.Method {
		case http.MethodGet:
			targets, err := d.streamlink.Targets()
			if err != nil {
				http.Error(w, "Streamlink targets could not be read", http.StatusBadGateway)
				return
			}
			writeJSON(w, targets, http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var target StreamlinkTarget
			if err := decodeJSON(w, r, &target); err != nil {
				http.Error(w, "Invalid Streamlink target", http.StatusBadRequest)
				return
			}
			stored, err := d.streamlink.Create(target)
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, ErrStreamlinkTargetExists) {
					status = http.StatusConflict
				}
				http.Error(w, err.Error(), status)
				return
			}
			writeJSON(w, stored, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if !strings.HasPrefix(remainder, "targets/") {
		http.NotFound(w, r)
		return
	}
	item := strings.TrimPrefix(remainder, "targets/")
	probe := strings.HasSuffix(item, "/probe")
	if probe {
		item = strings.TrimSuffix(item, "/probe")
	}
	id, err := url.PathUnescape(item)
	if err != nil || id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	targets, err := d.streamlink.Targets()
	if err != nil {
		http.Error(w, "Streamlink targets could not be read", http.StatusBadGateway)
		return
	}
	var existing StreamlinkTarget
	for _, target := range targets {
		if target.ID == id {
			existing = target
			break
		}
	}
	if existing.ID == "" {
		http.NotFound(w, r)
		return
	}
	if probe {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		if d.streamlinkProber == nil {
			http.Error(w, "Streamlink probe is unavailable", http.StatusServiceUnavailable)
			return
		}
		result, err := d.streamlinkProber.Probe(r.Context(), existing.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, result, http.StatusOK)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, existing, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var target StreamlinkTarget
		if err := decodeJSON(w, r, &target); err != nil {
			http.Error(w, "Invalid Streamlink target", http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(target.URL) != strings.TrimSpace(existing.URL) {
			http.Error(w, "Streamlink target URL is immutable; create a new target for a different URL", http.StatusConflict)
			return
		}
		target.ID = id
		stored, err := d.streamlink.Upsert(target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, stored, http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if d.sourcesTargets != nil {
			people, err := d.sourcesTargets.People()
			if err != nil {
				http.Error(w, "People bindings could not be checked", http.StatusBadGateway)
				return
			}
			for _, person := range people {
				for _, binding := range person.Bindings {
					if AccountPlatform(binding.Platform) == PlatformStreamlink && strings.EqualFold(strings.TrimSpace(binding.AccountID), id) {
						http.Error(w, "remove the Streamlink binding from person "+person.DisplayName+" before deleting this source", http.StatusConflict)
						return
					}
				}
			}
		}
		if d.accounts != nil {
			if _, found := d.accounts.DeliveryRule(PlatformStreamlink, id); found {
				http.Error(w, "delete the Streamlink delivery rule before deleting this source", http.StatusConflict)
				return
			}
		}
		if err := d.streamlink.Delete(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "active or has pending delivery") {
				status = http.StatusConflict
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) sourcesTargetsAPI(w http.ResponseWriter, r *http.Request) {
	if d.sourcesTargets == nil {
		http.Error(w, "Monitor targets are unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		value, err := d.sourcesTargets.Read()
		if err != nil {
			http.Error(w, "Monitor targets could not be read", http.StatusBadGateway)
			return
		}
		writeJSON(w, value, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request SourcesTargetsRequest
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}
		value, err := d.sourcesTargets.Update(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, value, http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

type sourceRegistryRequest struct {
	Platform    string `json:"platform"`
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
	RoomID      string `json:"room_id,omitempty"`
	StatusURL   string `json:"status_url,omitempty"`
	StatusPath  string `json:"status_path,omitempty"`
	StartDate   string `json:"start_date,omitempty"`
	Enabled     bool   `json:"enabled"`
}

type sourceRegistryUpdateRequest struct {
	sourceRegistryRequest
	Revision uint64 `json:"revision"`
}

func (q sourceRegistryRequest) source() Source {
	return Source{Platform: q.Platform, AccountID: q.AccountID, DisplayName: q.DisplayName, TargetURL: q.TargetURL, RoomID: q.RoomID, StatusURL: q.StatusURL, StatusPath: q.StatusPath, StartDate: q.StartDate, Enabled: q.Enabled}
}

func (d *Dashboard) sourceRegistryAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.sourceRegistry == nil {
		http.Error(w, "Source registry unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			if !d.requireSession(w, r, true) {
				return
			}
			writeJSON(w, d.registrySourceViews(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var q sourceRegistryRequest
			if err := decodeJSON(w, r, &q); err != nil {
				http.Error(w, "Invalid source", 400)
				return
			}
			s, err := d.sourceRegistry.Create(q.source())
			if err != nil {
				status := 400
				if errors.Is(err, ErrSourceDuplicate) {
					status = 400
				}
				http.Error(w, err.Error(), status)
				return
			}
			writeJSON(w, d.registrySourceView(s), http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", 405)
		}
		return
	}
	parts := strings.Split(remainder, "/")
	id, err := url.PathUnescape(parts[0])
	if err != nil || id == "" || len(parts) > 2 {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 && parts[1] == "apply" {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		if d.sourceApplyPlanner == nil {
			http.Error(w, "Source apply planner unavailable", http.StatusServiceUnavailable)
			return
		}
		var q struct {
			Revision uint64 `json:"revision"`
		}
		if err := decodeJSON(w, r, &q); err != nil || q.Revision == 0 {
			http.Error(w, "Invalid apply request", http.StatusBadRequest)
			return
		}
		s, err := d.sourceRegistry.Get(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if q.Revision != s.Revision {
			http.Error(w, "stale source revision", http.StatusConflict)
			return
		}
		plan, err := d.sourceApplyPlanner.Plan(s, nil)
		if err != nil {
			if errors.Is(err, ErrSourceApplyUnavailable) {
				http.Error(w, "source is not eligible for manual apply", http.StatusConflict)
			} else {
				http.Error(w, "source apply planning failed", http.StatusBadRequest)
			}
			return
		}
		writeJSON(w, plan, http.StatusOK)
		return
	}
	if len(parts) == 2 && (parts[1] == "enable" || parts[1] == "disable") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		s, err := d.sourceRegistry.SetEnabled(id, parts[1] == "enable")
		if err != nil {
			if errors.Is(err, ErrSourceNotFound) {
				http.NotFound(w, r)
			} else {
				http.Error(w, err.Error(), 400)
			}
			return
		}
		view := d.registrySourceView(s)
		status := http.StatusOK
		if !view.Runtime.EnabledApplied {
			status = http.StatusAccepted
		}
		writeJSON(w, view, status)
		return
	}
	if r.Method == http.MethodGet && !d.requireSession(w, r, true) {
		return
	}
	s, err := d.sourceRegistry.Get(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, d.registrySourceView(s), http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var q sourceRegistryUpdateRequest
		if err := decodeJSON(w, r, &q); err != nil {
			http.Error(w, "Invalid source", 400)
			return
		}
		if q.Revision == 0 || q.Revision != s.Revision {
			http.Error(w, "stale source revision", http.StatusConflict)
			return
		}
		prev := s
		requested := q.source()
		s, err = d.sourceRegistry.Update(id, requested)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if s.Enabled && s.State != SourceStatePendingApply && sourceOperationalFieldsChanged(prev, s) {
			applied, stateErr := d.sourceRegistry.SetState(id, SourceStatePendingApply)
			if stateErr != nil {
				http.Error(w, fmt.Sprintf("source state could not be synchronized: %v", stateErr), http.StatusBadGateway)
				return
			}
			s = applied
		}
		writeJSON(w, d.registrySourceView(s), http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if d.sourcesTargets != nil {
			people, e := d.sourcesTargets.People()
			if e != nil {
				http.Error(w, "People bindings could not be checked", 502)
				return
			}
			for _, p := range people {
				for _, b := range p.Bindings {
					if b.SourceID == id {
						http.Error(w, "source is bound", 409)
						return
					}
				}
			}
		}
		if err := d.sourceRegistry.Delete(id); err != nil {
			if errors.Is(err, ErrSourceBound) {
				http.Error(w, err.Error(), 409)
			} else if errors.Is(err, ErrSourceNotFound) {
				http.NotFound(w, r)
			} else {
				http.Error(w, err.Error(), 400)
			}
			return
		}
		archived, err := d.sourceRegistry.Get(id)
		if err != nil {
			http.Error(w, "archived source could not be read", http.StatusBadGateway)
			return
		}
		writeJSON(w, d.registrySourceView(archived), http.StatusOK)
	default:
		http.Error(w, "Method not allowed", 405)
	}
}

func sourceOperationalFieldsChanged(a, b Source) bool {
	platformA := strings.ToLower(strings.TrimSpace(a.Platform))
	platformB := strings.ToLower(strings.TrimSpace(b.Platform))
	if platformA != platformB {
		return true
	}
	if operationalAccountID(platformA, a.AccountID) != operationalAccountID(platformB, b.AccountID) {
		return true
	}
	if !equalOperationalURL(a.TargetURL, b.TargetURL) || !equalOperationalURL(a.StatusURL, b.StatusURL) {
		return true
	}
	if strings.TrimSpace(a.RoomID) != strings.TrimSpace(b.RoomID) {
		return true
	}
	if operationalStatusPath(platformA, a.StatusPath) != operationalStatusPath(platformB, b.StatusPath) {
		return true
	}
	return strings.TrimSpace(a.StartDate) != strings.TrimSpace(b.StartDate) || a.Enabled != b.Enabled
}

func operationalAccountID(platform, raw string) string {
	account := strings.ToLower(strings.TrimSpace(raw))
	switch platform {
	case "x", "instagram", "youtube", "tiktok":
		return strings.TrimPrefix(account, "@")
	default:
		return account
	}
}

func operationalStatusPath(platform, raw string) string {
	path := strings.TrimSpace(raw)
	if path == "" && (platform == "showroom" || platform == "tiktoklive") {
		return "/"
	}
	return path
}

func equalOperationalURL(rawA, rawB string) bool {
	a := strings.TrimSpace(rawA)
	b := strings.TrimSpace(rawB)
	if a == b {
		return true
	}
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil || ua.Scheme == "" || ub.Scheme == "" || ua.Host == "" || ub.Host == "" {
		return false
	}
	if !strings.EqualFold(ua.Scheme, ub.Scheme) ||
		!strings.EqualFold(ua.Hostname(), ub.Hostname()) ||
		ua.Port() != ub.Port() ||
		ua.RawQuery != ub.RawQuery ||
		ua.Fragment != ub.Fragment {
		return false
	}
	if (ua.User == nil) != (ub.User == nil) {
		return false
	}
	if ua.User != nil && ua.User.String() != ub.User.String() {
		return false
	}
	return strings.TrimRight(ua.EscapedPath(), "/") == strings.TrimRight(ub.EscapedPath(), "/")
}

func (d *Dashboard) sourceOptionsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	options, err := d.sourceOptions()
	if err != nil {
		http.Error(w, "Source options could not be read", http.StatusBadGateway)
		return
	}
	platform := AccountPlatform(strings.ToLower(strings.TrimSpace(r.URL.Query().Get("platform"))))
	if platform != "" {
		filtered := make([]SourceOption, 0, len(options))
		for _, option := range options {
			if option.Platform == platform {
				filtered = append(filtered, option)
			}
		}
		options = filtered
	}
	writeJSON(w, options, http.StatusOK)
}

// bindDeliveryRuleRegistrySource keeps the identity selected in the delivery
// editor authoritative in the People store as well. It only applies to a
// registered source: legacy/manual delivery rules remain compatible.
func (d *Dashboard) bindDeliveryRuleRegistrySource(rule RoomDeliveryRule) (func() error, error) {
	noop := func() error { return nil }
	if d.sourceRegistry == nil || d.sourcesTargets == nil || strings.TrimSpace(rule.PersonID) == "" {
		return noop, nil
	}
	platform := normalizeDeliverySourcePlatform(rule.SourcePlatform)
	accountID := strings.TrimSpace(rule.RoomKey)
	var source Source
	foundSource := false
	for _, candidate := range d.sourceRegistry.List() {
		if candidate.Platform == string(platform) && strings.EqualFold(candidate.AccountID, accountID) {
			source, foundSource = candidate, true
			break
		}
	}
	if !foundSource {
		return noop, nil
	}
	if !source.Enabled {
		return noop, fmt.Errorf("source %q is disabled", source.ID)
	}
	people, err := d.sourcesTargets.People()
	if err != nil {
		return noop, err
	}
	var selected Person
	foundPerson := false
	for _, person := range people {
		if person.ID == strings.TrimSpace(rule.PersonID) {
			selected, foundPerson = clonePerson(person), true
			break
		}
	}
	if !foundPerson {
		return noop, fmt.Errorf("person %q not found", rule.PersonID)
	}

	matchingBinding := func(binding PersonSourceBinding) bool {
		if strings.TrimSpace(binding.SourceID) != "" {
			return strings.TrimSpace(binding.SourceID) == source.ID
		}
		return strings.EqualFold(strings.TrimSpace(binding.Platform), source.Platform) && strings.EqualFold(strings.TrimSpace(binding.AccountID), source.AccountID)
	}
	// A person may have an older handle-only shadow before its canonical
	// Registry binding. Check for that authoritative SourceID first so saving a
	// delivery rule never attaches the same SourceID to the shadow as well.
	authoritativeBindings := 0
	for _, person := range people {
		for _, binding := range person.Bindings {
			if strings.TrimSpace(binding.SourceID) != strings.TrimSpace(source.ID) {
				continue
			}
			if person.ID != selected.ID {
				return noop, fmt.Errorf("source %q is already bound to person %q", source.ID, person.ID)
			}
			authoritativeBindings++
		}
	}
	if authoritativeBindings > 1 {
		return noop, fmt.Errorf("source %q has multiple authoritative bindings", source.ID)
	}
	for _, person := range people {
		for _, binding := range person.Bindings {
			if strings.TrimSpace(binding.SourceID) != "" || !matchingBinding(binding) {
				continue
			}
			if person.ID != selected.ID {
				return noop, fmt.Errorf("source %q is already bound to person %q", source.ID, person.ID)
			}
		}
	}
	if authoritativeBindings == 1 {
		return noop, nil
	}
	selectedBinding := -1
	for _, person := range people {
		for index, binding := range person.Bindings {
			if !matchingBinding(binding) {
				continue
			}
			if person.ID != selected.ID {
				return noop, fmt.Errorf("source %q is already bound to person %q", source.ID, person.DisplayName)
			}
			selectedBinding = index
			break
		}
		if selectedBinding >= 0 {
			break
		}
	}
	if selectedBinding >= 0 && strings.TrimSpace(selected.Bindings[selectedBinding].SourceID) != "" {
		return noop, nil
	}

	previous := clonePerson(selected)
	if selectedBinding >= 0 {
		binding := &selected.Bindings[selectedBinding]
		binding.SourceID = source.ID
		binding.Platform = source.Platform
		binding.AccountID = source.AccountID
		binding.Handle = firstNonEmpty(binding.Handle, source.RoomID, source.TargetURL, source.AccountID)
		binding.DisplayName = firstNonEmpty(binding.DisplayName, source.DisplayName, rule.SourceDisplayName, source.AccountID)
	} else {
		selected.Bindings = append(selected.Bindings, PersonSourceBinding{
			ID:          deterministicID("binding", selected.ID, source.ID),
			SourceID:    source.ID,
			Platform:    source.Platform,
			AccountID:   source.AccountID,
			Handle:      firstNonEmpty(source.RoomID, source.TargetURL, source.AccountID),
			DisplayName: firstNonEmpty(source.DisplayName, rule.SourceDisplayName, source.AccountID),
			Enabled:     true,
		})
	}
	d.populateRegistryBindings(&selected)
	if err := d.validateRegistryBindings(selected, true); err != nil {
		return noop, err
	}
	if _, err := d.sourcesTargets.UpsertPerson(selected); err != nil {
		return noop, err
	}
	return func() error {
		_, err := d.sourcesTargets.UpsertPerson(previous)
		return err
	}, nil
}

func rollbackDeliveryRulePersonBinding(rollback func() error, cause error) error {
	if rollback == nil {
		return cause
	}
	if err := rollback(); err != nil {
		return fmt.Errorf("%v; person binding rollback failed: %w", cause, err)
	}
	return cause
}

func (d *Dashboard) saveDeliveryRule(rule RoomDeliveryRule) (RoomDeliveryRule, error) {
	platform := normalizeDeliverySourcePlatform(rule.SourcePlatform)
	rule.SourcePlatform = platform
	rule.RoomKey = strings.TrimSpace(rule.RoomKey)
	if platform == PlatformShowroom && (rule.BilibiliEnabled || rule.BilibiliAccountID != "" || rule.BilibiliPartition != 0 || rule.BilibiliCopyright != 0 || rule.BilibiliDTime != 0 || rule.BilibiliLine != "" || rule.BilibiliSubmit != "" || rule.BilibiliDynamic != "" || rule.BilibiliNoReprint) {
		if d.deliveryConfig == nil {
			return RoomDeliveryRule{}, fmt.Errorf("Showroom Bilibili backend is unavailable: delivery config store is not configured")
		}
		normalized, err := d.deliveryConfig.NormalizeRuleBackend(rule)
		if err != nil {
			return RoomDeliveryRule{}, err
		}
		rule = normalized
	}
	previous, existed := d.accounts.DeliveryRule(platform, rule.RoomKey)
	rollbackPersonBinding, err := d.bindDeliveryRuleRegistrySource(rule)
	if err != nil {
		return RoomDeliveryRule{}, err
	}
	if err := d.accounts.UpsertRoomRule(rule); err != nil {
		return RoomDeliveryRule{}, rollbackDeliveryRulePersonBinding(rollbackPersonBinding, err)
	}
	stored, _ := d.accounts.DeliveryRule(platform, rule.RoomKey)
	if d.deliveryConfig != nil && platform == PlatformShowroom {
		if err := d.deliveryConfig.ApplyRule(stored); err != nil {
			if existed {
				_ = d.accounts.UpsertRoomRule(previous)
			} else {
				_ = d.accounts.DeleteRoomRule(platform, rule.RoomKey)
			}
			return RoomDeliveryRule{}, rollbackDeliveryRulePersonBinding(rollbackPersonBinding, fmt.Errorf("runtime delivery config could not be synchronized: %w", err))
		}
	}
	return stored, nil
}

func (d *Dashboard) deliveryRulesAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.accounts == nil {
		http.Error(w, "Delivery settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.RoomRules(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var rule RoomDeliveryRule
			if err := decodeJSON(w, r, &rule); err != nil {
				http.Error(w, "Invalid delivery rule", http.StatusBadRequest)
				return
			}
			stored, err := d.saveDeliveryRule(rule)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, stored, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	parts := strings.Split(remainder, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	platformText, err := url.PathUnescape(parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	accountID, err := url.PathUnescape(parts[1])
	if err != nil || strings.TrimSpace(accountID) == "" {
		http.NotFound(w, r)
		return
	}
	platform := normalizeDeliverySourcePlatform(AccountPlatform(platformText))
	if !validPlatform(platform) {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		rule, found := d.accounts.DeliveryRule(platform, accountID)
		if !found {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, rule, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var rule RoomDeliveryRule
		if err := decodeJSON(w, r, &rule); err != nil {
			http.Error(w, "Invalid delivery rule", http.StatusBadRequest)
			return
		}
		rule.SourcePlatform = platform
		rule.RoomKey = accountID
		stored, err := d.saveDeliveryRule(rule)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, stored, http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		previous, found := d.accounts.DeliveryRule(platform, accountID)
		if !found {
			http.NotFound(w, r)
			return
		}
		if d.deliveryConfig != nil && platform == PlatformShowroom {
			disabled := previous
			disabled.TelegramEnabled = false
			disabled.TelegramTargetIDs = nil
			disabled.BilibiliEnabled = false
			disabled.AcfunEnabled = false
			if err := d.deliveryConfig.ApplyRule(disabled); err != nil {
				http.Error(w, "runtime delivery config could not be synchronized", http.StatusBadGateway)
				return
			}
		}
		if err := d.accounts.DeleteRoomRule(platform, accountID); err != nil {
			if d.deliveryConfig != nil && platform == PlatformShowroom {
				_ = d.deliveryConfig.ApplyRule(previous)
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

type IntegrationView struct {
	Platform    AccountPlatform `json:"platform"`
	Enabled     bool            `json:"enabled"`
	Writable    bool            `json:"writable"`
	PersistedBy string          `json:"persisted_by"`
	EnforcedBy  string          `json:"enforced_by"`
	Detail      string          `json:"detail,omitempty"`
	UpdatedAt   time.Time       `json:"updated_at,omitempty"`
}

func (d *Dashboard) peopleAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.sourcesTargets == nil {
		http.Error(w, "People settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			if !d.requireSession(w, r, true) {
				return
			}
			people, err := d.sourcesTargets.People()
			if err != nil {
				http.Error(w, "People settings could not be read", http.StatusBadGateway)
				return
			}
			writeJSON(w, people, http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var person Person
			if err := decodeJSON(w, r, &person); err != nil {
				http.Error(w, "Invalid person", http.StatusBadRequest)
				return
			}
			d.populateRegistryBindings(&person)
			if err := d.validateRegistryBindings(person, false); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			stored, err := d.sourcesTargets.UpsertPerson(person)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, stored, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if strings.Contains(remainder, "/") {
		http.NotFound(w, r)
		return
	}
	id, err := url.PathUnescape(remainder)
	if err != nil || strings.TrimSpace(id) == "" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !d.requireSession(w, r, true) {
			return
		}
		person, found, err := d.sourcesTargets.Person(id)
		if err != nil {
			http.Error(w, "People settings could not be read", http.StatusBadGateway)
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, person, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var person Person
		if err := decodeJSON(w, r, &person); err != nil {
			http.Error(w, "Invalid person", http.StatusBadRequest)
			return
		}
		person.ID = id
		d.populateRegistryBindings(&person)
		if err := d.validateRegistryBindings(person, true); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stored, err := d.sourcesTargets.UpsertPerson(person)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, stored, http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if err := d.sourcesTargets.DeletePerson(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) populateRegistryBindings(person *Person) {
	if d.sourceRegistry == nil {
		return
	}
	for i := range person.Bindings {
		b := &person.Bindings[i]
		if b.SourceID == "" {
			continue
		}
		if s, err := d.sourceRegistry.Get(strings.TrimSpace(b.SourceID)); err == nil {
			if b.Platform == "" {
				b.Platform = s.Platform
			}
			if b.AccountID == "" {
				b.AccountID = s.AccountID
			}
			if b.Handle == "" {
				b.Handle = s.AccountID
			}
		}
	}
}

func (d *Dashboard) validateRegistryBindings(person Person, updating bool) error {
	if d.sourceRegistry == nil {
		return nil
	}
	var existing Person
	if updating && d.sourcesTargets != nil {
		existing, _, _ = d.sourcesTargets.Person(person.ID)
	}
	for _, b := range person.Bindings {
		if strings.TrimSpace(b.SourceID) == "" {
			if updating {
				found := false
				for _, eb := range existing.Bindings {
					if eb.ID == b.ID {
						found = true
						break
					}
				}
				if found {
					continue
				}
			}
			return fmt.Errorf("source_id is required for new binding")
		}
		s, err := d.sourceRegistry.Get(strings.TrimSpace(b.SourceID))
		if err != nil {
			return fmt.Errorf("source %q not found", b.SourceID)
		}
		if !s.Enabled {
			if updating {
				found := false
				for _, eb := range existing.Bindings {
					if eb.ID == b.ID {
						found = true
						break
					}
				}
				if found {
					continue
				}
			}
			return fmt.Errorf("source %q is disabled", b.SourceID)
		}
		if strings.ToLower(strings.TrimSpace(b.Platform)) != s.Platform || !strings.EqualFold(strings.TrimSpace(b.AccountID), s.AccountID) {
			return fmt.Errorf("binding does not match source %q", b.SourceID)
		}
	}
	return nil
}

func (d *Dashboard) notificationRulesAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.accounts == nil {
		http.Error(w, "Notification settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.NotificationRules(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var rule NotificationRule
			if err := decodeJSON(w, r, &rule); err != nil {
				http.Error(w, "Invalid notification rule", http.StatusBadRequest)
				return
			}
			if err := d.accounts.UpsertNotificationRule(rule); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, findNotificationRule(d.accounts.NotificationRules(), rule.ID), http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if strings.Contains(remainder, "/") {
		http.NotFound(w, r)
		return
	}
	id, err := url.PathUnescape(remainder)
	if err != nil || strings.TrimSpace(id) == "" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		rule := findNotificationRule(d.accounts.NotificationRules(), id)
		if rule.ID == "" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, rule, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var rule NotificationRule
		if err := decodeJSON(w, r, &rule); err != nil {
			http.Error(w, "Invalid notification rule", http.StatusBadRequest)
			return
		}
		rule.ID = id
		if err := d.accounts.UpsertNotificationRule(rule); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, findNotificationRule(d.accounts.NotificationRules(), id), http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if err := d.accounts.DeleteNotificationRule(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func findNotificationRule(rules []NotificationRule, id string) NotificationRule {
	for _, rule := range rules {
		if rule.ID == id {
			return rule
		}
	}
	return NotificationRule{}
}

func (d *Dashboard) integrationsAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.accounts == nil {
		http.Error(w, "Integration settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, d.integrationViews(), http.StatusOK)
		return
	}
	if remainder == "showroom-bilibili" {
		remainder = string(PlatformBilibili)
	}
	if strings.Contains(remainder, "/") {
		http.NotFound(w, r)
		return
	}
	platform := AccountPlatform(strings.ToLower(strings.TrimSpace(remainder)))
	if !integrationManagedPlatform(platform) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &request); err != nil || request.Enabled == nil {
		http.Error(w, "enabled is required", http.StatusBadRequest)
		return
	}
	if err := d.setIntegrationEnabled(platform, *request.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for _, value := range d.integrationViews() {
		if value.Platform == platform {
			writeJSON(w, value, http.StatusOK)
			return
		}
	}
	http.NotFound(w, r)
}

func integrationManagedPlatform(platform AccountPlatform) bool {
	switch platform {
	case PlatformTelegram, PlatformX, PlatformInstagram, PlatformYouTube, PlatformShowroom, PlatformStreamlink, PlatformBilibili, PlatformAcfun:
		return true
	default:
		return false
	}
}

func (d *Dashboard) integrationViews() []IntegrationView {
	platforms := []AccountPlatform{PlatformTelegram, PlatformX, PlatformInstagram, PlatformYouTube, PlatformShowroom, PlatformStreamlink, PlatformBilibili, PlatformAcfun}
	out := make([]IntegrationView, 0, len(platforms))
	for _, platform := range platforms {
		value := IntegrationView{Platform: platform, Enabled: d.accounts.PlatformEnabled(platform), Writable: true, PersistedBy: "gotorelay.db (SQLite)", EnforcedBy: "runtime policy"}
		var source *SourcesXStore
		switch platform {
		case PlatformX:
			source = d.sourcesX
		case PlatformInstagram:
			source = d.sourcesInstagram
		case PlatformYouTube:
			source = d.sourcesYoutube
		}
		if source != nil {
			cfg, err := source.Read()
			if err != nil {
				value.Writable = false
				value.Detail = "source YAML could not be read"
			} else {
				value.Enabled = value.Enabled && cfg.Enabled
				value.PersistedBy = "idol-monitor config.yaml"
				value.EnforcedBy = "source monitor platform gate"
				value.UpdatedAt = cfg.UpdatedAt
			}
		} else if platform == PlatformX || platform == PlatformInstagram || platform == PlatformYouTube {
			value.Writable = false
			value.Detail = "source config is not connected"
		}
		if d.showroomBilibili != nil && (platform == PlatformTelegram || platform == PlatformBilibili || platform == PlatformAcfun) {
			cfg, err := d.showroomBilibili.ReadPlatform(platform)
			if err != nil {
				value.Writable = false
				value.Detail = "Showroom config could not be read"
			} else {
				value.Enabled = value.Enabled && cfg.Enabled
				value.PersistedBy = "gotorelay.db + Showroom config.json"
				value.EnforcedBy = "route policy + Showroom uploader flag"
				value.UpdatedAt = cfg.UpdatedAt
				value.Detail = fmt.Sprintf("configured rooms: %d", cfg.RoomCount)
			}
		}
		if platform == PlatformStreamlink {
			if d.streamlink == nil {
				value.Writable = false
				value.Detail = "Streamlink recorder config is not connected"
			} else if cfg, err := d.streamlink.Read(); err != nil {
				value.Writable = false
				value.Detail = "Streamlink recorder config could not be read"
			} else {
				value.Enabled = value.Enabled && cfg.Enabled
				value.PersistedBy = "gotorelay.db + streamlink-recorder config.json"
				value.EnforcedBy = "route policy + streamlink-recorder process gate"
				value.UpdatedAt = cfg.UpdatedAt
				value.Detail = fmt.Sprintf("configured targets: %d", len(cfg.Targets))
			}
		}
		if platform == PlatformShowroom {
			value.PersistedBy = "gotorelay.db (SQLite)"
			value.EnforcedBy = "GotoBot Showroom consumers only"
			value.Detail = "the external recorder master switch is not present in this source snapshot"
		}
		out = append(out, value)
	}
	return out
}

func (d *Dashboard) setIntegrationEnabled(platform AccountPlatform, enabled bool) error {
	previous := d.accounts.PlatformEnabled(platform)
	if _, err := d.accounts.SetPlatformEnabled(platform, enabled); err != nil {
		return fmt.Errorf("integration setting could not be saved: %w", err)
	}
	rollback := func() { _, _ = d.accounts.SetPlatformEnabled(platform, previous) }
	var err error
	switch platform {
	case PlatformX:
		if d.sourcesX == nil {
			err = fmt.Errorf("X source config is not connected")
		} else {
			_, err = d.sourcesX.SetEnabled(enabled)
		}
	case PlatformInstagram:
		if d.sourcesInstagram == nil {
			err = fmt.Errorf("Instagram source config is not connected")
		} else {
			_, err = d.sourcesInstagram.SetEnabled(enabled)
		}
	case PlatformYouTube:
		if d.sourcesYoutube == nil {
			err = fmt.Errorf("YouTube source config is not connected")
		} else {
			_, err = d.sourcesYoutube.SetEnabled(enabled)
		}
	case PlatformStreamlink:
		if d.streamlink == nil {
			err = fmt.Errorf("Streamlink recorder config is not connected")
		} else {
			_, err = d.streamlink.SetEnabled(enabled)
		}
	case PlatformTelegram, PlatformBilibili, PlatformAcfun:
		if d.showroomBilibili != nil {
			_, err = d.showroomBilibili.SetPlatformEnabled(platform, enabled)
		}
	}
	if err != nil {
		rollback()
		return fmt.Errorf("platform configuration could not be saved: %w", err)
	}
	return nil
}

func (d *Dashboard) adminAPI(w http.ResponseWriter, r *http.Request) {
	if !d.requireSession(w, r, true) {
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	if path == "" {
		http.NotFound(w, r)
		return
	}
	switch {
	case path == "source-options":
		d.sourceOptionsAPI(w, r)
	case path == "source-identities/resolve":
		d.sourceIdentityResolveAPI(w, r)
	case path == "delivery/biliup-options":
		d.biliupOptionsAPI(w, r)
	case path == "delivery/format-preview":
		d.deliveryFormatPreviewAPI(w, r)
	case path == "delivery/rules" || strings.HasPrefix(path, "delivery/rules/"):
		d.deliveryRulesAPI(w, r, childPath(path, "delivery/rules"))
	case path == "integrations/showroom-bilibili":
		d.showroomBilibiliAPI(w, r)
	case path == "integrations/qq-link":
		d.qqLinkSettingsAPI(w, r)
	case path == "integrations/qq-link/room":
		d.qqLinkRoomAPI(w, r)
	case path == "showroom/rooms":
		d.showroomRoomsConfigAPI(w, r)
	case path == "integrations" || strings.HasPrefix(path, "integrations/"):
		d.integrationsAPI(w, r, childPath(path, "integrations"))
	case path == "people/bind-source":
		d.bindSourceToPersonAPI(w, r)
	case path == "people" || strings.HasPrefix(path, "people/"):
		d.peopleAPI(w, r, childPath(path, "people"))
	case path == "sources/registry" || strings.HasPrefix(path, "sources/registry/"):
		d.sourceRegistryAPI(w, r, childPath(path, "sources/registry"))
	case path == "notifications/rules" || strings.HasPrefix(path, "notifications/rules/"):
		d.notificationRulesAPI(w, r, childPath(path, "notifications/rules"))
	case path == "sources/x":
		d.sourcesXAPI(w, r)
	case path == "sources/instagram":
		d.sourcesAPI(w, r, d.sourcesInstagram)
	case path == "sources/youtube":
		d.sourcesAPI(w, r, d.sourcesYoutube)
	case path == "sources/streamlink" || strings.HasPrefix(path, "sources/streamlink/"):
		d.streamlinkAPI(w, r, childPath(path, "sources/streamlink"))
	case path == "sources/targets":
		d.sourcesTargetsAPI(w, r)
	case path == "collectors/state":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorStateAPI(w, r)
	case path == "collectors/archive":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorArchiveAPI(w, r)
	case path == "collectors/overview":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorOverviewAPI(w, r)
	case path == "collectors/stream":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorStreamAPI(w, r)
	case path == "collectors/run":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorRunAPI(w, r)
	case path == "collectors/replay":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorReplayAPI(w, r)
	case path == "collectors/replay/refresh-timestamps":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorReplayTimestampAPI(w, r)
	case path == "collectors/replay/resolve":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.collectorReplayResolveAPI(w, r)
	case path == "accounts" || strings.HasPrefix(path, "accounts/"):
		d.accountsAPI(w, r, childPath(path, "accounts"))
	case path == "y2a" || strings.HasPrefix(path, "y2a/"):
		d.y2aAPI(w, r, childPath(path, "y2a"))
	case path == "cookies" || strings.HasPrefix(path, "cookies/"):
		d.cookieManagerAPI(w, r, childPath(path, "cookies"))
	case path == "instagram/recovery":
		d.instagramRecoveryAPI(w, r)
	case path == "instagram/cookies" || strings.HasPrefix(path, "instagram/cookies/"):
		d.instagramCookiesAPI(w, r, childPath(path, "instagram/cookies"))
	case path == "overview":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.overview(w, r)
	case path == "tasks" || strings.HasPrefix(path, "tasks/"):
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.taskAPI(w, r, childPath(path, "tasks"))
	case path == "system/disk":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.diskStatusAPI(w, r)
	case path == "media/abandon":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.abandonMediaAPI(w, r)
	case path == "media/release":
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.releaseMediaAPI(w, r)
	case path == "targets" || strings.HasPrefix(path, "targets/"):
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.targetAPI(w, r, childPath(path, "targets"))
	case path == "routes" || strings.HasPrefix(path, "routes/"):
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.routeAPI(w, r, childPath(path, "routes"))
	case path == "audit":
		if !d.requireOperationsAdmin(w) {
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, d.manager.Audit(), http.StatusOK)
	case path == "p3" || strings.HasPrefix(path, "p3/"):
		if !d.requireOperationsAdmin(w) {
			return
		}
		d.p3API(w, r, childPath(path, "p3"))
	default:
		http.NotFound(w, r)
	}
}

func (d *Dashboard) cookieManagerAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.cookieManager == nil {
		http.Error(w, "Cookie settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		entries, err := d.cookieManager.List()
		if err != nil {
			http.Error(w, "Cookie settings could not be read", http.StatusInternalServerError)
			return
		}
		writeJSON(w, entries, http.StatusOK)
		return
	}
	if remainder == "capabilities" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, map[string]bool{"instagram_shared_pool": d.cookieManager.instagramPoolActive}, http.StatusOK)
		return
	}
	if remainder == "scopes" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, d.cookieManager.UsageScopes(), http.StatusOK)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	if strings.HasSuffix(remainder, "/usage/recover") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		targetID := strings.TrimSuffix(remainder, "/usage/recover")
		if targetID == "" || strings.Contains(targetID, "/") {
			http.Error(w, "Invalid cookie target", http.StatusBadRequest)
			return
		}
		if err := d.cookieManager.RecoverCookieUsage(targetID, r.URL.Query().Get("slot"), r.URL.Query().Get("scope")); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not assigned") || strings.Contains(err.Error(), "not configured") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, map[string]string{"status": "recovered"}, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/usage") {
		if r.Method != http.MethodPut {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		targetID := strings.TrimSuffix(remainder, "/usage")
		if targetID == "" || strings.Contains(targetID, "/") {
			http.Error(w, "Invalid cookie target", http.StatusBadRequest)
			return
		}
		var request struct {
			Scopes []string `json:"scopes"`
		}
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid cookie usage request", http.StatusBadRequest)
			return
		}
		if err := d.cookieManager.SetCookieUsage(targetID, r.URL.Query().Get("slot"), request.Scopes); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not configured") || strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, map[string]string{"status": "saved"}, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/delete") {
		if r.Method != http.MethodDelete {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		targetID := strings.TrimSuffix(remainder, "/delete")
		if targetID == "" || strings.Contains(targetID, "/") {
			http.Error(w, "Invalid cookie target", http.StatusBadRequest)
			return
		}
		if err := d.cookieManager.Delete(targetID, r.URL.Query().Get("slot")); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "not configured") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, map[string]string{"status": "deleted"}, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/login-check") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		targetID := strings.TrimSuffix(remainder, "/login-check")
		if targetID == "" || strings.Contains(targetID, "/") {
			http.Error(w, "Invalid cookie target", http.StatusBadRequest)
			return
		}
		result, err := d.cookieManager.CheckLogin(r.Context(), targetID, r.URL.Query().Get("slot"))
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "not configured") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, result, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/check") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		targetID := strings.TrimSuffix(remainder, "/check")
		if targetID == "" || strings.Contains(targetID, "/") {
			http.Error(w, "Invalid cookie target", http.StatusBadRequest)
			return
		}
		var request struct {
			URL string `json:"url"`
		}
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid cookie check request", http.StatusBadRequest)
			return
		}
		result, err := d.cookieManager.Check(r.Context(), targetID, r.URL.Query().Get("slot"), request.URL)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "not configured") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, result, http.StatusOK)
		return
	}
	if r.Method != http.MethodPost || strings.Contains(remainder, "/") {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	targetID, err := url.PathUnescape(remainder)
	if err != nil || targetID == "" {
		http.Error(w, "Invalid cookie target", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maximumInstagramCookieBytes+1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Cookie upload could not be read", http.StatusBadRequest)
		return
	}
	entry, err := d.cookieManager.Upload(targetID, r.URL.Query().Get("slot"), raw)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	if scope := strings.TrimSpace(r.URL.Query().Get("scope")); scope != "" {
		if err := d.cookieManager.SetCookieUsage(targetID, r.URL.Query().Get("slot"), []string{scope}); err != nil {
			if rollbackErr := d.cookieManager.RollbackUpload(targetID, r.URL.Query().Get("slot"), entry.BackupFileName); rollbackErr != nil {
				http.Error(w, "Cookie purpose assignment failed and file rollback needs recovery; backup was preserved", http.StatusInternalServerError)
				return
			}
			http.Error(w, "Cookie purpose assignment failed; previous account file was restored", http.StatusBadRequest)
			return
		}
	}
	writeJSON(w, entry, http.StatusOK)
}

func (d *Dashboard) instagramCookiesAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.instagramCookies == nil {
		http.Error(w, "Instagram cookie settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		slots, err := d.instagramCookies.List()
		if err != nil {
			http.Error(w, "Instagram cookie settings could not be read", http.StatusInternalServerError)
			return
		}
		writeJSON(w, slots, http.StatusOK)
		return
	}
	if r.Method != http.MethodPost || strings.Contains(remainder, "/") {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	slotID, err := url.PathUnescape(remainder)
	if err != nil || slotID == "" {
		http.Error(w, "Invalid Instagram cookie slot", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maximumInstagramCookieBytes+1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Instagram cookie upload could not be read", http.StatusBadRequest)
		return
	}
	slot, err := d.instagramCookies.Upload(slotID, raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, slot, http.StatusOK)
}

func (d *Dashboard) requireOperationsAdmin(w http.ResponseWriter) bool {
	if d.manager != nil && d.ledger != nil {
		return true
	}
	http.Error(w, "Operations administration is unavailable", http.StatusServiceUnavailable)
	return false
}

// openListTargetsAPI manages OpenList destination metadata only. Tokens are
// resolved from the credential store and are never read or written here.
func (d *Dashboard) openListTargetsAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if !d.requireAdminWriteForMutation(w, r) {
		return
	}
	if remainder == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.OpenListTargets(), http.StatusOK)
		case http.MethodPost:
			var target OpenListTarget
			if err := decodeJSON(w, r, &target); err != nil {
				http.Error(w, "Invalid OpenList target", http.StatusBadRequest)
				return
			}
			if err := d.accounts.UpsertOpenListTarget(target); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			d.refreshOpenListTargets()
			writeJSON(w, target, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		return
	}
	parts := strings.Split(strings.Trim(remainder, "/"), "/")
	if len(parts) == 0 || len(parts) > 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil || id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 {
		if parts[1] != "enabled" || r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Enabled bool `json:"enabled"`
		}
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid enabled state", http.StatusBadRequest)
			return
		}
		updated, err := d.accounts.SetOpenListTargetEnabled(id, request.Enabled)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		d.refreshOpenListTargets()
		writeJSON(w, updated, http.StatusOK)
		return
	}
	switch r.Method {
	case http.MethodGet:
		for _, target := range d.accounts.OpenListTargets() {
			if target.ID == id {
				writeJSON(w, target, http.StatusOK)
				return
			}
		}
		http.NotFound(w, r)
	case http.MethodPut:
		current, found := func() (OpenListTarget, bool) {
			for _, target := range d.accounts.OpenListTargets() {
				if target.ID == id {
					return target, true
				}
			}
			return OpenListTarget{}, false
		}()
		if !found {
			http.NotFound(w, r)
			return
		}
		var payload OpenListTarget
		if err := decodeJSON(w, r, &payload); err != nil {
			http.Error(w, "Invalid OpenList target", http.StatusBadRequest)
			return
		}
		payload.ID = id
		if payload.Enabled == false && current.Enabled {
			// An omitted enabled flag on a partial edit must not silently
			// disable a live target; preserve the stored value.
			payload.Enabled = current.Enabled
		}
		if err := d.accounts.UpsertOpenListTarget(payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.refreshOpenListTargets()
		writeJSON(w, payload, http.StatusOK)
	case http.MethodDelete:
		if err := d.accounts.DeleteOpenListTarget(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		d.refreshOpenListTargets()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// requireAdminWriteForMutation allows GET without the write gate while still
// requiring operations-admin authorization and a CSRF token for mutations.
func (d *Dashboard) requireAdminWriteForMutation(w http.ResponseWriter, r *http.Request) bool {
	if !d.requireOperationsAdmin(w) {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	return d.requireAdminWrite(w, r)
}

func (d *Dashboard) accountsAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.accounts == nil {
		http.Error(w, "Account settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if remainder == "openlist-targets" || strings.HasPrefix(remainder, "openlist-targets/") {
		d.openListTargetsAPI(w, r, strings.TrimPrefix(strings.TrimPrefix(remainder, "openlist-targets"), "/"))
		return
	}
	if strings.HasSuffix(remainder, "/verify") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		id := strings.TrimPrefix(strings.TrimSuffix(remainder, "/verify"), "targets/")
		if id == "" || strings.Contains(id, "/") || d.verifier == nil {
			if d.verifier == nil {
				http.Error(w, "Telegram verification is unavailable", http.StatusServiceUnavailable)
			} else {
				http.NotFound(w, r)
			}
			return
		}
		target := findTelegramTarget(d.accounts.TelegramTargets(), id)
		if target.ID == "" {
			http.NotFound(w, r)
			return
		}
		if err := d.verifier.VerifyTelegramTarget(r.Context(), target); err != nil {
			if _, saveErr := d.accounts.MarkTelegramTargetFailed(id, time.Now().UTC()); saveErr != nil {
				http.Error(w, "Telegram verification failed; status could not be saved", http.StatusInternalServerError)
				return
			}
			http.Error(w, "Telegram verification failed", http.StatusBadGateway)
			return
		}
		verified, err := d.accounts.MarkTelegramTargetVerified(id, time.Now().UTC())
		if err != nil {
			http.Error(w, "Telegram verification could not be saved", http.StatusInternalServerError)
			return
		}
		writeJSON(w, verified, http.StatusOK)
		return
	}
	if strings.HasPrefix(remainder, "targets/") {
		itemPath := strings.TrimPrefix(remainder, "targets/")
		if strings.HasSuffix(itemPath, "/enabled") {
			if r.Method != http.MethodPut {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !d.requireAdminWrite(w, r) {
				return
			}
			id, err := url.PathUnescape(strings.TrimSuffix(itemPath, "/enabled"))
			if err != nil || id == "" || strings.Contains(id, "/") {
				http.NotFound(w, r)
				return
			}
			var request struct {
				Enabled bool `json:"enabled"`
			}
			if err := decodeJSON(w, r, &request); err != nil {
				http.Error(w, "Invalid enabled state", http.StatusBadRequest)
				return
			}
			updated, err := d.accounts.SetTelegramTargetEnabled(id, request.Enabled)
			if err != nil {
				status := http.StatusBadRequest
				if strings.Contains(err.Error(), "not found") {
					status = http.StatusNotFound
				}
				http.Error(w, err.Error(), status)
				return
			}
			writeJSON(w, updated, http.StatusOK)
			return
		}

		id, err := url.PathUnescape(itemPath)
		if err != nil || id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			target := findTelegramTarget(d.accounts.TelegramTargets(), id)
			if target.ID == "" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, target, http.StatusOK)
		case http.MethodPut:
			if !d.requireAdminWrite(w, r) {
				return
			}
			previous := findTelegramTarget(d.accounts.TelegramTargets(), id)
			if previous.ID == "" {
				http.NotFound(w, r)
				return
			}
			var request struct {
				ID          string          `json:"id,omitempty"`
				Platform    AccountPlatform `json:"platform,omitempty"`
				DisplayName string          `json:"display_name"`
				ChatID      int64           `json:"chat_id"`
				AdminAlert  *bool           `json:"admin_alert,omitempty"`
			}
			if err := decodeJSON(w, r, &request); err != nil {
				http.Error(w, "Invalid Telegram target", http.StatusBadRequest)
				return
			}
			target := previous
			target.ID = id
			target.Platform = PlatformTelegram
			target.DisplayName = request.DisplayName
			target.ChatID = request.ChatID
			if request.AdminAlert != nil {
				target.AdminAlert = *request.AdminAlert
			}
			// Target enablement and verification have dedicated endpoints. Editing
			// display metadata must not silently disable a verified destination, but
			// changing the destination address invalidates the old verification.
			if target.ChatID != previous.ChatID {
				target.Enabled = false
				target.Verification = TargetPending
				target.VerifiedAt = time.Time{}
				target.LastFailure = ""
			} else {
				target.Enabled = previous.Enabled
				target.Verification = previous.Verification
				target.VerifiedAt = previous.VerifiedAt
				target.LastFailure = previous.LastFailure
			}
			if err := d.accounts.UpsertTelegramTarget(target); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, findTelegramTarget(d.accounts.TelegramTargets(), id), http.StatusOK)
		case http.MethodDelete:
			if !d.requireAdminWrite(w, r) {
				return
			}
			if err := d.accounts.DeleteTelegramTarget(id); err != nil {
				status := http.StatusConflict
				if strings.Contains(err.Error(), "not found") {
					status = http.StatusNotFound
				}
				http.Error(w, err.Error(), status)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	if strings.HasSuffix(remainder, "/cookie") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		id := strings.TrimSuffix(remainder, "/cookie")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Cookie JSON is invalid", http.StatusBadRequest)
			return
		}
		account, err := d.accounts.ImportCookieJSON(id, raw)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, "Cookie import rejected", status)
			return
		}
		writeJSON(w, account, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/recover") {
		if r.Method != http.MethodPut {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		id := strings.TrimSuffix(remainder, "/recover")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		recovered, err := d.accounts.RecoverAccount(id, time.Now().UTC())
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, recovered, http.StatusOK)
		return
	}
	switch remainder {
	case "":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.Accounts(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var account Account
			if err := decodeJSON(w, r, &account); err != nil {
				http.Error(w, "Invalid account", http.StatusBadRequest)
				return
			}
			if err := d.accounts.UpsertAccount(account); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, findAccount(d.accounts.Accounts(), account.ID), http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	case "targets":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.TelegramTargets(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var target TelegramTarget
			if err := decodeJSON(w, r, &target); err != nil {
				http.Error(w, "Invalid Telegram target", http.StatusBadRequest)
				return
			}
			// Saving an address does not prove the bot belongs to that chat or
			// can post there. Only the no-media verifier may enable a target.
			target.Platform = PlatformTelegram
			target.Enabled = false
			target.Verification = TargetPending
			target.VerifiedAt = time.Time{}
			target.LastFailure = ""
			if err := d.accounts.UpsertTelegramTarget(target); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, findTelegramTarget(d.accounts.TelegramTargets(), target.ID), http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	case "rooms":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.accounts.RoomRules(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var rule RoomDeliveryRule
			if err := decodeJSON(w, r, &rule); err != nil {
				http.Error(w, "Invalid room delivery rule", http.StatusBadRequest)
				return
			}
			if rule.SourcePlatform == "" {
				rule.SourcePlatform = PlatformShowroom
			}
			stored, err := d.saveDeliveryRule(rule)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, stored, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	case "failures":
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, d.accounts.Failures(), http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func findAccount(accounts []Account, id string) Account {
	for _, account := range accounts {
		if account.ID == id {
			return account
		}
	}
	return Account{}
}

func findTelegramTarget(targets []TelegramTarget, id string) TelegramTarget {
	for _, target := range targets {
		if target.ID == id {
			return target
		}
	}
	return TelegramTarget{}
}

func childPath(path, collection string) string {
	if path == collection {
		return ""
	}
	return strings.TrimPrefix(path, collection+"/")
}

func (d *Dashboard) overview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	today := now.In(time.Local)
	todayStart := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.Local)
	counts := map[string]int{}
	queueCounts := map[tasks.QueueState]int{}
	warnings := 0
	retryable := 0
	mediaRetained := 0
	cleanupPending := 0
	todayDone := 0
	todayFailed := 0
	if err := d.ledger.WalkRecords(r.Context(), func(record tasks.Record) bool {
		counts[string(record.Status)]++
		if record.Queue.State != "" {
			queueCounts[record.Queue.State]++
		}
		if record.Warning != "" {
			warnings++
		}
		if record.Retryable(now.UTC()) {
			retryable++
		}
		if len(record.ArtifactPaths) > 0 && record.Status != tasks.StatusCleaned {
			mediaRetained++
		}
		if record.Status == tasks.StatusCleanupPending {
			cleanupPending++
		}
		if !record.CreatedAt.IsZero() && !record.CreatedAt.In(time.Local).Before(todayStart) {
			switch record.Status {
			case tasks.StatusDone, tasks.StatusCleaned:
				todayDone++
			case tasks.StatusFailed:
				todayFailed++
			}
		}
		return true
	}); err != nil {
		http.Error(w, "Task ledger unavailable", http.StatusServiceUnavailable)
		return
	}
	events := map[string]int{}
	if d.store != nil {
		events = d.store.Summary()
	}
	writeJSON(w, map[string]any{
		"tasks":         counts,
		"queue":         queueCounts,
		"task_warnings": warnings,
		"task_summary": map[string]int{
			"retryable":       retryable,
			"media_retained":  mediaRetained,
			"cleanup_pending": cleanupPending,
			"today_done":      todayDone,
			"today_failed":    todayFailed,
		},
		"targets":         len(d.manager.Targets()),
		"routes":          len(d.manager.Routes()),
		"route_authority": d.manager.RouteAuthority(),
		"event_summary":   events,
		"capabilities": map[string]bool{
			"accounts":              d.accounts != nil,
			"showroom":              d.showroom != nil,
			"p3":                    d.p3 != nil,
			"telegram_verification": d.verifier != nil,
		},
		"generated_at": time.Now().UTC(),
	}, http.StatusOK)
}

func (d *Dashboard) taskAPI(w http.ResponseWriter, r *http.Request, remainder string) {
	if remainder == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		views, err := d.filteredTasks(r)
		if err != nil {
			http.Error(w, "Task ledger unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, views, http.StatusOK)
		return
	}
	if strings.HasSuffix(remainder, "/cancel") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		d.cancelTask(w, r, strings.TrimSuffix(remainder, "/cancel"))
		return
	}
	if strings.HasSuffix(remainder, "/retry") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		d.retryTask(w, r, strings.TrimSuffix(remainder, "/retry"))
		return
	}
	if strings.HasSuffix(remainder, "/reconcile") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		d.reconcileTask(w, r, strings.TrimSuffix(remainder, "/reconcile"))
		return
	}
	if strings.Contains(remainder, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	record, found := d.ledger.Get(remainder)
	if !found {
		http.NotFound(w, r)
		return
	}
	view := d.taskView(record, time.Now().UTC())
	view.ExecutionSteps = record.ExecutionSteps
	view.ExecutionStepsDropped = record.ExecutionStepsDropped
	writeJSON(w, view, http.StatusOK)
}

// reconcileTask settles uncertain OpenList targets through read-only remote
// verification. It never triggers a retry or a media deletion.
func (d *Dashboard) reconcileTask(w http.ResponseWriter, r *http.Request, id string) {
	if strings.TrimSpace(id) == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if d.openListReconciler == nil {
		http.Error(w, "OpenList reconciliation unavailable", http.StatusServiceUnavailable)
		return
	}
	var request struct {
		TargetID string `json:"target_id"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		http.Error(w, "Invalid reconciliation request", http.StatusBadRequest)
		return
	}
	record, err := d.openListReconciler.ReconcileOpenListTaskDelivery(r.Context(), id, request.TargetID)
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	if d.manager != nil {
		_ = d.manager.AddAudit("task.reconcile.openlist", id, "read-only per-file OpenList reconciliation")
	}
	writeJSON(w, d.taskView(record, time.Now().UTC()), http.StatusOK)
}

// cancelTask stops a task through the same worker entry point the API uses, so
// the panel cannot bypass the "no upload in flight" guard.
func (d *Dashboard) cancelTask(w http.ResponseWriter, r *http.Request, id string) {
	if strings.TrimSpace(id) == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if d.canceler == nil {
		http.Error(w, "Cancel unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, found := d.ledger.Get(id); !found {
		http.NotFound(w, r)
		return
	}
	record, err := d.canceler.CancelTask(r.Context(), id)
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	if d.manager != nil {
		_ = d.manager.AddAudit("task.cancel", id, "operator canceled task from dashboard")
	}
	writeJSON(w, d.taskView(record, time.Now().UTC()), http.StatusOK)
}

// diskStatusAPI reports the numbers the panel needs to explain a pause.
// It is read-only and never triggers any cleanup.
func (d *Dashboard) diskStatusAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	probe := d.diskProbePath
	if probe == "" {
		probe = "."
	}
	free := diskFreeBytes(probe)
	paused, overflow := 0, 0
	if d.ledger != nil {
		if err := d.ledger.WalkRecords(r.Context(), func(record tasks.Record) bool {
			switch {
			case record.Status == tasks.StatusPending && strings.HasPrefix(record.Warning, "磁盘空间"):
				paused++
			case record.Status == tasks.StatusCleanupPending || record.Status == tasks.StatusFailed:
				overflow++
			}
			return true
		}); err != nil {
			http.Error(w, "Task ledger unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	payload := map[string]any{
		"free_bytes": free,
		"known":      free >= 0,
		"thresholds": map[string]int64{
			"warn":     20 << 30,
			"pause":    5 << 30,
			"critical": 1 << 30,
		},
		"paused_tasks":     paused,
		"retained_records": overflow,
		"generated_at":     time.Now().UTC(),
	}
	if free >= 0 {
		switch {
		case free < 1<<30:
			payload["state"] = "critical"
		case free < 5<<30:
			payload["state"] = "paused"
		case free < 20<<30:
			payload["state"] = "warning"
		default:
			payload["state"] = "ok"
		}
	} else {
		payload["state"] = "unknown"
	}
	writeJSON(w, payload, http.StatusOK)
}

func decodeMediaBody(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return nil, false
	}
	var body struct {
		TaskID   string `json:"task_id"`
		TargetID string `json:"target_id"`
		Reason   string `json:"reason"`
		Confirm  string `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return nil, false
	}
	if strings.TrimSpace(body.TaskID) == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return nil, false
	}
	return map[string]string{
		"task_id":   strings.TrimSpace(body.TaskID),
		"target_id": strings.TrimSpace(body.TargetID),
		"reason":    strings.TrimSpace(body.Reason),
		"confirm":   strings.TrimSpace(body.Confirm),
	}, true
}

// auditOperator returns the identity recorded for an operator action. The
// configured login user is the human the session belongs to; the client IP is
// appended so the audit trail can tell sessions apart even though the panel
// has a single administrator.
func (d *Dashboard) auditOperator(r *http.Request) string {
	operator := "panel"
	if d.loginUser != "" {
		operator = d.loginUser
	}
	return operator + "(" + d.clientIP(r) + ")"
}

// writeMediaActionResponse emits the task view plus an explicit audit
// receipt. A failed audit entry is never silently swallowed: the response
// says the action was applied but the audit could not be recorded, and the
// failure is logged server-side.
func writeMediaActionResponse(w http.ResponseWriter, view TaskView, auditErr error) {
	response := map[string]any{"task": view}
	if auditErr != nil {
		response["audit_recorded"] = false
		response["audit_error"] = "操作已生效，但审计记录写入失败，请检查服务日志"
		log.Printf("media action audit write failed for task %s: %v", view.ID, auditErr)
	} else {
		response["audit_recorded"] = true
	}
	writeJSON(w, response, http.StatusOK)
}

// abandonMediaAPI gives up on one delivery target. It never deletes media.
// The operator decision is stored durably on the delivery (with reason and
// identity) because the cleanup gates require that audit record before a
// skipped target may stop holding the artifact.
func (d *Dashboard) abandonMediaAPI(w http.ResponseWriter, r *http.Request) {
	if !d.requireAdminWrite(w, r) {
		return
	}
	body, ok := decodeMediaBody(w, r)
	if !ok {
		return
	}
	if d.ledger == nil {
		http.Error(w, "Task ledger not configured", http.StatusServiceUnavailable)
		return
	}
	if body["reason"] == "" {
		http.Error(w, "reason is required: the abandon decision must be auditable", http.StatusBadRequest)
		return
	}
	record, err := d.ledger.AbandonDelivery(body["task_id"], body["target_id"], d.auditOperator(r), body["reason"], time.Now().UTC())
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	var auditErr error
	if d.manager != nil {
		auditErr = d.manager.AddAudit("media.abandon", body["task_id"], "target "+body["target_id"]+" by "+d.auditOperator(r)+": "+body["reason"])
	}
	writeMediaActionResponse(w, d.taskView(record, time.Now().UTC()), auditErr)
}

// releaseMediaAPI marks media as reclaimable by the janitor.
//
// The request carries a task id, never a path: the artifact list comes from
// the ledger, so the panel cannot ask the server to delete an arbitrary file.
// The janitor still re-checks ownership, containment and shared references,
// and remains the only component that deletes. A successful response means
// the release was approved; it does not mean the file is already gone.
func (d *Dashboard) releaseMediaAPI(w http.ResponseWriter, r *http.Request) {
	if !d.requireAdminWrite(w, r) {
		return
	}
	body, ok := decodeMediaBody(w, r)
	if !ok {
		return
	}
	if d.ledger == nil {
		http.Error(w, "Task ledger not configured", http.StatusServiceUnavailable)
		return
	}
	// Two-step confirmation: the operator must retype the task id.
	if body["confirm"] != body["task_id"] {
		http.Error(w, "confirmation does not match the task id", http.StatusBadRequest)
		return
	}
	record, err := d.ledger.ReleaseMedia(body["task_id"], time.Now().UTC())
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	var auditErr error
	if d.manager != nil {
		auditErr = d.manager.AddAudit("media.release", body["task_id"], "media released for cleanup by "+d.auditOperator(r))
	}
	writeMediaActionResponse(w, d.taskView(record, time.Now().UTC()), auditErr)
}

func (d *Dashboard) retryTask(w http.ResponseWriter, r *http.Request, id string) {
	if strings.TrimSpace(id) == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if d.retryer == nil {
		http.Error(w, "Retry unavailable", http.StatusServiceUnavailable)
		return
	}
	original, _ := d.ledger.Get(id)
	updated, err := d.ledger.PrepareRetry(id, time.Now().UTC())
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Task is not retryable while its artifact is retained", http.StatusConflict)
		return
	}
	if err := d.retryer.Retry(r.Context(), updated.Task); err != nil {
		if rollbackErr := d.ledger.RollbackPreparedRetry(id, updated, original); rollbackErr != nil {
			http.Error(w, "Retry queue error; task state requires review", http.StatusInternalServerError)
			return
		}
		http.Error(w, "Retry queue error", http.StatusInternalServerError)
		return
	}
	_ = d.manager.AddAudit("task.retry", id, "manual retained-artifact retry")
	writeJSON(w, d.taskView(updated, time.Now().UTC()), http.StatusAccepted)
}

func (d *Dashboard) targetAPI(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.manager.Targets(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var target Target
			if err := decodeJSON(w, r, &target); err != nil {
				http.Error(w, "Invalid target", http.StatusBadRequest)
				return
			}
			created, err := d.manager.CreateTarget(target)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, created, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var target Target
		if err := decodeJSON(w, r, &target); err != nil {
			http.Error(w, "Invalid target", http.StatusBadRequest)
			return
		}
		updated, err := d.manager.UpdateTarget(id, target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, updated, http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if err := d.manager.DeleteTarget(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) routeAPI(w http.ResponseWriter, r *http.Request, id string) {
	if id == "preview" {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		var source tasks.RouteSource
		if err := decodeJSON(w, r, &source); err != nil {
			http.Error(w, "Invalid route preview", http.StatusBadRequest)
			return
		}
		preview, err := d.manager.Preview(source)
		if err != nil {
			http.Error(w, "Route preview unavailable", http.StatusInternalServerError)
			return
		}
		writeJSON(w, preview, http.StatusOK)
		return
	}
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, d.manager.Routes(), http.StatusOK)
		case http.MethodPost:
			if !d.requireAdminWrite(w, r) {
				return
			}
			var rule RouteRule
			if err := decodeJSON(w, r, &rule); err != nil {
				http.Error(w, "Invalid route", http.StatusBadRequest)
				return
			}
			created, err := d.manager.CreateRoute(rule)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, created, http.StatusCreated)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	if strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var rule RouteRule
		if err := decodeJSON(w, r, &rule); err != nil {
			http.Error(w, "Invalid route", http.StatusBadRequest)
			return
		}
		updated, err := d.manager.UpdateRoute(id, rule)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, updated, http.StatusOK)
	case http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		if err := d.manager.DeleteRoute(id); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) filteredTasks(r *http.Request) ([]TaskView, error) {
	statusFilter := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("status")))
	kindFilter := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("kind")))
	queueFilter := tasks.QueueState(r.URL.Query().Get("queue_state"))
	sourceFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	targetFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target")))
	searchFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	retryableOnly := r.URL.Query().Get("retryable") == "true"
	failedOnly := r.URL.Query().Get("failed_only") == "true"
	activeOnly := r.URL.Query().Get("active_only") == "true"
	completedOnly := r.URL.Query().Get("completed_only") == "true"
	runningOnly := r.URL.Query().Get("running_only") == "true"
	failureKind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("failure_kind")))
	failedFirst := r.URL.Query().Get("failed_first") == "true"
	order := r.URL.Query().Get("order")
	now := time.Now().UTC()
	since := taskTimeBoundary(now, r.URL.Query().Get("time_range"))
	limit := queryLimit(r, 100, 500)
	views := make([]TaskView, 0, limit)
	less := func(a, b TaskView) bool {
		if failedFirst && (a.Status == tasks.StatusFailed) != (b.Status == tasks.StatusFailed) {
			return a.Status == tasks.StatusFailed
		}
		switch order {
		case "oldest":
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.Before(b.CreatedAt)
			}
		case "updated":
			if !a.UpdatedAt.Equal(b.UpdatedAt) {
				return a.UpdatedAt.After(b.UpdatedAt)
			}
		default:
			if !a.CreatedAt.Equal(b.CreatedAt) {
				return a.CreatedAt.After(b.CreatedAt)
			}
		}
		return a.ID < b.ID
	}
	var externalCleanup map[string]StreamlinkCleanupReceipt
	if d.streamlink != nil {
		externalCleanup = d.streamlink.CleanupReceipts()
	}
	err := d.ledger.WalkRecords(r.Context(), func(record tasks.Record) bool {
		rank := TaskView{ID: record.ID, CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt, Status: record.Status}
		if len(views) == limit && !less(rank, views[len(views)-1]) {
			return true
		}
		view := taskViewWithStreamlinkReceipts(record, now, externalCleanup)
		if queueFilter != "" && view.QueueState != queueFilter {
			return true
		}
		if kindFilter != "" && strings.ToLower(string(view.Kind)) != kindFilter {
			return true
		}
		if statusFilter != "" && strings.ToLower(string(view.Status)) != statusFilter {
			return true
		}
		if sourceFilter != "" && !strings.Contains(strings.ToLower(strings.Join([]string{view.Source.Site, view.Source.Account, view.Source.ContentID}, " ")), sourceFilter) {
			return true
		}
		if targetFilter != "" && !viewHasTarget(view, targetFilter) {
			return true
		}
		if searchFilter != "" && !strings.Contains(strings.ToLower(strings.Join([]string{view.ID, view.Source.Site, view.Source.Account, view.Source.ContentID}, " ")), searchFilter) {
			return true
		}
		if retryableOnly && !view.Retryable {
			return true
		}
		if failedOnly && view.Status != tasks.StatusFailed {
			return true
		}
		if completedOnly && view.Status != tasks.StatusDone && view.Status != tasks.StatusCleaned {
			return true
		}
		if runningOnly && view.Status != tasks.StatusDownloading && view.Status != tasks.StatusUploading {
			return true
		}
		if activeOnly && view.Status != tasks.StatusPending && view.Status != tasks.StatusDownloading && view.Status != tasks.StatusUploading {
			return true
		}
		if !since.IsZero() && view.CreatedAt.Before(since) {
			return true
		}
		if failureKind != "" && !taskMatchesFailureKind(view, failureKind) {
			return true
		}
		index := sort.Search(len(views), func(i int) bool { return less(view, views[i]) })
		if len(views) < limit {
			views = append(views, TaskView{})
		}
		copy(views[index+1:], views[index:])
		views[index] = view
		return true
	})
	return views, err
}

func taskTimeBoundary(now time.Time, value string) time.Time {
	switch strings.TrimSpace(strings.ToLower(value)) {
	case "today":
		local := now.In(time.Local)
		return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	case "24h":
		return now.Add(-24 * time.Hour)
	case "7d":
		return now.Add(-7 * 24 * time.Hour)
	case "30d":
		return now.Add(-30 * 24 * time.Hour)
	default:
		return time.Time{}
	}
}

func taskMatchesFailureKind(view TaskView, kind string) bool {
	if view.Status != tasks.StatusFailed {
		return false
	}
	failedDeliveries := 0
	telegramFailures := 0
	for _, delivery := range view.Deliveries {
		if delivery.Status != tasks.DeliveryFailed {
			continue
		}
		failedDeliveries++
		if delivery.Platform == "" || delivery.Platform == tasks.PlatformTelegram {
			telegramFailures++
		}
	}
	switch kind {
	case "download":
		return failedDeliveries == 0
	case "telegram":
		return telegramFailures > 0
	case "file_missing":
		return !view.MediaRetained
	default:
		return true
	}
}

// TaskView is deliberately separate from tasks.Record so operations endpoints
// cannot accidentally disclose artifacts, media paths, access hashes, or raw
// producer source strings that contain absolute file paths.
type TaskView struct {
	ID                    string         `json:"id"`
	Entry                 string         `json:"entry"`
	Kind                  tasks.Kind     `json:"kind"`
	Source                SourceView     `json:"source"`
	Status                tasks.Status   `json:"status"`
	Error                 string         `json:"error,omitempty"`
	Warning               string         `json:"warning,omitempty"`
	RetryCount            int            `json:"retry_count"`
	ManagedByTGBot        bool           `json:"managed_by_tgbot"`
	Retryable             bool           `json:"retryable"`
	MediaRetained         bool           `json:"media_retained"`
	MediaPresence         string         `json:"media_presence"`
	PresenceEvidence      string         `json:"presence_evidence"`
	PresenceCheckedAt     time.Time      `json:"presence_checked_at"`
	CleanupAt             time.Time      `json:"cleanup_at,omitempty"`
	CleanupPolicy         string         `json:"cleanup_policy"`
	CleanupReason         string         `json:"cleanup_reason"`
	CleanupAttempts       int            `json:"cleanup_attempts"`
	NextCleanupAt         time.Time      `json:"next_cleanup_at,omitempty"`
	CleanupCompletedAt    time.Time      `json:"cleanup_completed_at,omitempty"`
	ExternalCleanupState  string         `json:"external_cleanup_state,omitempty"`
	CleanupEvidenceSource string         `json:"cleanup_evidence_source,omitempty"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
	Deliveries            []DeliveryView `json:"deliveries"`
	P3                    *P3TaskView    `json:"p3,omitempty"`

	ExecutionSteps        []tasks.ExecutionStep `json:"execution_steps,omitempty"`
	ExecutionStepsDropped int                   `json:"execution_steps_dropped,omitempty"`
	QueueState            tasks.QueueState      `json:"queue_state,omitempty"`
	StartedAt             *time.Time            `json:"started_at,omitempty"`
	FinishedAt            *time.Time            `json:"finished_at,omitempty"`
	LastExecutionTool     string                `json:"last_execution_tool,omitempty"`

	// Release is present only on records whose media an operator released.
	// It distinguishes "approved, deletion still pending" from "deleted";
	// the janitor remains the only component that deletes.
	Release *MediaReleaseView `json:"release,omitempty"`
	// Artifacts carries the lifecycle evidence of the retained media
	// without ever exposing a path: states (quarantined, retained, deleted)
	// and the last cleanup error are what the panel needs to explain why
	// media is still on disk.
	Artifacts []ArtifactEvidenceView `json:"artifacts,omitempty"`
}

// ArtifactEvidenceView is the path-free artifact projection for the panel.
// Paths never leave the server: the panel explains lifecycle, not locations.
type ArtifactEvidenceView struct {
	State              string    `json:"state"`
	Owner              string    `json:"owner,omitempty"`
	SizeBytes          int64     `json:"size_bytes,omitempty"`
	LastError          string    `json:"last_error,omitempty"`
	DeletePolicy       string    `json:"delete_policy,omitempty"`
	RetainUntil        time.Time `json:"retain_until,omitempty"`
	Presence           string    `json:"presence"`
	PresenceEvidence   string    `json:"presence_evidence"`
	CleanupCompletedAt time.Time `json:"cleanup_completed_at,omitempty"`
}

// MediaReleaseView tells the panel exactly where a released artifact stands.
// Deletion is asynchronous: an approved release does not mean the file is
// already gone, and the panel must never claim otherwise.
type MediaReleaseView struct {
	State        string    `json:"state"`
	CleanupAfter time.Time `json:"cleanup_after,omitempty"`
	DeletionBy   string    `json:"deletion_by"`
}

type P3TaskView struct {
	RecordingID    string        `json:"recording_id"`
	RoomKey        string        `json:"room_key"`
	RoomName       string        `json:"room_name,omitempty"`
	GroupName      string        `json:"group_name,omitempty"`
	State          tasks.P3State `json:"state"`
	SourceState    tasks.P3State `json:"source_state"`
	FileName       string        `json:"file_name,omitempty"`
	RetentionUntil time.Time     `json:"retention_until,omitempty"`
}

type SourceView struct {
	Site      string `json:"site,omitempty"`
	Account   string `json:"account,omitempty"`
	ContentID string `json:"content_id,omitempty"`
}

type DeliveryView struct {
	ReceiptConfirmed         bool                 `json:"receipt_confirmed"`
	TargetID                 string               `json:"target_id"`
	DisplayName              string               `json:"display_name"`
	Kind                     tasks.PeerKind       `json:"kind"`
	TelegramID               int64                `json:"telegram_id,omitempty"`
	Username                 string               `json:"username,omitempty"`
	Required                 bool                 `json:"required"`
	Status                   tasks.DeliveryStatus `json:"status"`
	Error                    string               `json:"error,omitempty"`
	Attempts                 int                  `json:"attempts"`
	UpdatedAt                time.Time            `json:"updated_at,omitempty"`
	Platform                 tasks.Platform       `json:"platform,omitempty"`
	AccountID                string               `json:"account_id,omitempty"`
	ExternalID               string               `json:"external_id,omitempty"`
	ExternalURL              string               `json:"external_url,omitempty"`
	RemotePaths              []string             `json:"remote_paths,omitempty"`
	RemoteState              string               `json:"remote_state,omitempty"`
	ReceiptStrength          string               `json:"receipt_strength,omitempty"`
	BilibiliPublicationState string               `json:"bilibili_publication_state,omitempty"`
	DiagnosticCode           string               `json:"diagnostic_code,omitempty"`
	DiagnosticHint           string               `json:"diagnostic_hint,omitempty"`
	ReceiptVerifiedAt        time.Time            `json:"receipt_verified_at,omitempty"`
	SeasonID                 string               `json:"season_id,omitempty"`
	CollectionStatus         string               `json:"collection_status,omitempty"`
	CollectionError          string               `json:"collection_error,omitempty"`
	CollectionAttempts       int                  `json:"collection_attempts,omitempty"`
	CollectionNextRetryAt    *time.Time           `json:"collection_next_retry_at,omitempty"`
	DependsOn                []string             `json:"depends_on,omitempty"`
	// Abandon is the durable operator decision when the target was
	// deliberately given up on. Its absence on a skipped target means the
	// skip came from cancellation or retention expiry, not from a release.
	Abandon *DeliveryAbandonView `json:"abandon,omitempty"`
}

type DeliveryAbandonView struct {
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

var (
	windowsAbsolutePath = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|\\\\)[^\s"']+`)
	unixAbsolutePath    = regexp.MustCompile(`(?:^|[\s(])/(?:[^\s)\]}"']+)`)
)

func deliveryReceiptConfirmed(d tasks.Delivery) bool {
	if d.Status != tasks.DeliveryDone && d.Status != tasks.DeliverySuccess {
		return false
	}
	switch d.Platform {
	case tasks.PlatformBilibili:
		return d.VerifiedBilibiliReceipt()
	case tasks.PlatformOpenList:
		return d.VerifiedOpenListReceipt()
	default:
		return strings.TrimSpace(d.ExternalID) != "" && !d.ReceiptVerifiedAt.IsZero()
	}
}

func makeTaskView(record tasks.Record, now time.Time) TaskView {
	source := record.Task.RoutingSource()
	paths := taskArtifactPaths(record)
	presence, evidence := inspectTaskArtifacts(paths)
	view := TaskView{
		ID:                record.ID,
		QueueState:        record.Queue.State,
		Entry:             record.Entry,
		Kind:              record.Task.Kind,
		Source:            SourceView{Site: source.Site, Account: source.Account, ContentID: source.ContentID},
		Status:            record.Status,
		Error:             redactLocalPaths(record.Error),
		Warning:           redactLocalPaths(record.Warning),
		RetryCount:        record.RetryCount,
		ManagedByTGBot:    record.ManagedByTGBot,
		Retryable:         record.Retryable(now),
		MediaRetained:     len(paths) > 0 && record.Status != tasks.StatusCleaned,
		MediaPresence:     presence,
		PresenceEvidence:  evidence,
		PresenceCheckedAt: now,
		CleanupAt:         record.CleanupAfter,
		CleanupAttempts:   record.CleanupAttempts,
		NextCleanupAt:     record.NextCleanupAt,
		CreatedAt:         record.CreatedAt,
		UpdatedAt:         record.UpdatedAt,
		Deliveries:        make([]DeliveryView, 0, len(record.Deliveries)),
	}
	if !record.Queue.StartedAt.IsZero() {
		view.StartedAt = &record.Queue.StartedAt
	}
	if view.StartedAt != nil && !record.Queue.FinishedAt.IsZero() && !record.Queue.FinishedAt.Before(record.Queue.StartedAt) {
		view.FinishedAt = &record.Queue.FinishedAt
	}
	if steps := record.ExecutionSteps; len(steps) > 0 {
		last := steps[len(steps)-1]
		if last.Retry == record.RetryCount {
			view.LastExecutionTool = last.Tool
		}
	}
	deliveries := record.Deliveries
	if record.P3 != nil {
		view.P3 = &P3TaskView{RecordingID: record.P3.RecordingID, RoomKey: record.P3.RoomKey, RoomName: record.P3.RoomName, GroupName: record.P3.GroupName, State: record.P3.State, SourceState: record.P3.SourceState, FileName: record.P3.Artifact.FileName, RetentionUntil: record.P3.RetentionUntil}
		if view.CleanupAt.IsZero() {
			view.CleanupAt = record.P3.RetentionUntil
		}
		deliveries = record.P3.Deliveries
	}
	view.CleanupPolicy = taskCleanupPolicy(record, paths)
	view.CleanupCompletedAt = latestArtifactEvent(record, "cleanup_completed")
	view.CleanupReason = taskCleanupReason(record, now, presence, view.CleanupPolicy)
	switch record.Status {
	case tasks.StatusCleanupPending:
		view.Release = &MediaReleaseView{State: "approved_awaiting_cleanup", CleanupAfter: record.CleanupAfter, DeletionBy: "janitor"}
	case tasks.StatusCleaned:
		view.Release = &MediaReleaseView{State: "deleted", DeletionBy: "janitor"}
	}
	for _, artifact := range record.Artifacts {
		artifactPresence, artifactEvidence := inspectArtifactPath(artifact.Path)
		view.Artifacts = append(view.Artifacts, ArtifactEvidenceView{
			State:              string(artifact.State),
			Owner:              string(artifact.Owner),
			SizeBytes:          artifact.SizeBytes,
			LastError:          redactLocalPaths(artifact.LastError),
			DeletePolicy:       string(artifact.DeletePolicy),
			RetainUntil:        artifact.RetainUntil,
			Presence:           artifactPresence,
			PresenceEvidence:   artifactEvidence,
			CleanupCompletedAt: latestArtifactEventFor(artifact, "cleanup_completed"),
		})
	}
	for _, delivery := range deliveries {
		var nextRetry *time.Time
		if !delivery.CollectionNextRetryAt.IsZero() {
			t := delivery.CollectionNextRetryAt
			nextRetry = &t
		}
		var diagCode, diagHint string
		if delivery.Platform == tasks.PlatformBilibili && strings.TrimSpace(delivery.Error) != "" {
			diagCode, diagHint = deliveryruntime.ClassifyBilibiliError(redactLocalPaths(delivery.Error))
		}
		view.Deliveries = append(view.Deliveries, DeliveryView{
			TargetID:                 delivery.TargetID,
			ReceiptConfirmed:         deliveryReceiptConfirmed(delivery),
			DisplayName:              delivery.DisplayName,
			Kind:                     delivery.Target.Kind,
			TelegramID:               delivery.Target.ID,
			Username:                 delivery.Target.Username,
			Required:                 delivery.Required,
			Status:                   delivery.Status,
			Error:                    redactLocalPaths(delivery.Error),
			Attempts:                 delivery.Attempts,
			UpdatedAt:                delivery.UpdatedAt,
			Platform:                 delivery.Platform,
			AccountID:                delivery.AccountID,
			ExternalID:               delivery.ExternalID,
			ExternalURL:              delivery.ExternalURL,
			RemotePaths:              append([]string(nil), delivery.RemotePaths...),
			RemoteState:              delivery.RemoteState,
			ReceiptStrength:          delivery.OpenListReceiptStrength(),
			BilibiliPublicationState: delivery.BilibiliPublicationState(),
			DiagnosticCode:           diagCode,
			DiagnosticHint:           diagHint,
			ReceiptVerifiedAt:        delivery.ReceiptVerifiedAt,
			SeasonID:                 delivery.SeasonID,
			CollectionStatus:         delivery.CollectionStatus,
			CollectionError:          redactLocalPaths(delivery.CollectionError),
			CollectionAttempts:       delivery.CollectionAttempts,
			CollectionNextRetryAt:    nextRetry,
			DependsOn:                append([]string(nil), delivery.DependsOn...),
		})
		if delivery.Abandon != nil {
			view.Deliveries[len(view.Deliveries)-1].Abandon = &DeliveryAbandonView{
				At:     delivery.Abandon.At,
				By:     delivery.Abandon.By,
				Reason: delivery.Abandon.Reason,
			}
		}
	}
	return view
}

func taskArtifactPaths(record tasks.Record) []string {
	paths := make([]string, 0, len(record.ArtifactPaths)+len(record.Artifacts))
	seen := make(map[string]struct{}, cap(paths))
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for _, path := range record.ArtifactPaths {
		add(path)
	}
	for _, artifact := range record.Artifacts {
		add(artifact.Path)
	}
	return paths
}

func inspectArtifactPath(path string) (string, string) {
	if strings.TrimSpace(path) == "" {
		return "unknown", "no_path_in_ledger"
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "missing", "filesystem_lstat"
		}
		return "unknown", "filesystem_lstat_unavailable"
	}
	if !info.Mode().IsRegular() {
		return "path_present_non_regular", "filesystem_lstat"
	}
	return "present", "filesystem_lstat"
}

func inspectTaskArtifacts(paths []string) (string, string) {
	if len(paths) == 0 {
		return "unknown", "no_path_in_ledger"
	}
	present, missing, unknown := 0, 0, 0
	for _, path := range paths {
		state, _ := inspectArtifactPath(path)
		switch state {
		case "present":
			present++
		case "missing":
			missing++
		default:
			unknown++
		}
	}
	if present > 0 && (missing > 0 || unknown > 0) {
		return "partial", "filesystem_lstat"
	}
	if present > 0 {
		return "present", "filesystem_lstat"
	}
	if missing > 0 && unknown == 0 {
		return "missing", "filesystem_lstat"
	}
	if missing > 0 || unknown > 0 {
		return "unknown", "filesystem_lstat_partial"
	}
	return "unknown", "no_path_in_ledger"
}

func taskCleanupPolicy(record tasks.Record, paths []string) string {
	policies := make(map[string]struct{})
	for _, artifact := range record.Artifacts {
		if artifact.DeletePolicy != "" {
			policies[string(artifact.DeletePolicy)] = struct{}{}
		}
	}
	if len(policies) == 1 {
		for policy := range policies {
			return policy
		}
	}
	if len(policies) > 1 {
		return "mixed"
	}
	if len(paths) == 0 {
		return "unknown"
	}
	if record.ManagedByTGBot {
		return string(tasks.DeleteAfterRetention)
	}
	return string(tasks.DeleteByExternalOwner)
}

func latestArtifactEventFor(artifact tasks.ArtifactRef, action string) time.Time {
	var latest time.Time
	for _, event := range artifact.Events {
		if event.Action == action && event.At.After(latest) {
			latest = event.At
		}
	}
	return latest
}

func latestArtifactEvent(record tasks.Record, action string) time.Time {
	var latest time.Time
	for _, artifact := range record.Artifacts {
		if at := latestArtifactEventFor(artifact, action); at.After(latest) {
			latest = at
		}
	}
	return latest
}

func (d *Dashboard) taskView(record tasks.Record, now time.Time) TaskView {
	var receipts map[string]StreamlinkCleanupReceipt
	if d.streamlink != nil {
		receipts = d.streamlink.CleanupReceipts()
	}
	return taskViewWithStreamlinkReceipts(record, now, receipts)
}

func taskViewWithStreamlinkReceipts(record tasks.Record, now time.Time, receipts map[string]StreamlinkCleanupReceipt) TaskView {
	view := makeTaskView(record, now)
	if !strings.EqualFold(view.Source.Site, "streamlink") || receipts == nil {
		return view
	}
	receipt, ok := receipts[view.ID]
	if !ok {
		return view
	}
	view.CleanupEvidenceSource = "streamlink_recorder_status"
	view.ExternalCleanupState = receipt.CleanupState
	view.CleanupPolicy = string(tasks.DeleteByExternalOwner)
	view.CleanupAttempts = receipt.CleanupAttempts
	if parsed, err := time.Parse(time.RFC3339Nano, receipt.CleanupAt); err == nil {
		view.CleanupCompletedAt = parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339Nano, receipt.NextCleanupAt); err == nil {
		view.NextCleanupAt = parsed.UTC()
	}
	switch receipt.CleanupState {
	case "deleted":
		view.CleanupReason = "Streamlink 录制器状态记录源文件已清理。"
		if !view.CleanupCompletedAt.IsZero() {
			view.CleanupReason += " 记录时间：" + view.CleanupCompletedAt.Format(time.RFC3339)
		}
		if view.MediaPresence == "present" || view.MediaPresence == "partial" {
			view.CleanupReason += "；但跟踪路径仍可见，需核对是否被新文件占用。"
		}
	case "cleanup_pending":
		view.CleanupReason = "Streamlink 删除失败，等待录制器重试。"
		if !view.NextCleanupAt.IsZero() {
			view.CleanupReason += " 下次重试：" + view.NextCleanupAt.Format(time.RFC3339)
		}
		if receipt.LastError != "" {
			view.CleanupReason += " 原因：" + receipt.LastError
		}
	case "deleting":
		view.CleanupReason = "Streamlink 已保存删除意图，正在核对删除结果。"
	case "retained_manual":
		view.CleanupReason = "Streamlink 交付完成后仍保留源文件。"
		if receipt.RetainedReason != "" {
			view.CleanupReason += " 原因：" + receipt.RetainedReason
		}
	case "missing_unconfirmed":
		view.CleanupReason = "Streamlink 发现源路径已不存在，但没有确认是录制器完成了删除。"
		if receipt.LastError != "" {
			view.CleanupReason += " 状态：" + receipt.LastError
		}
	}
	return view
}

func taskCleanupReason(record tasks.Record, now time.Time, presence, policy string) string {
	if record.Status == tasks.StatusCleaned && presence == "present" {
		return "Janitor 记录为已清理，但文件路径仍存在；需要核对状态。"
	}
	if presence == "missing" && record.Status != tasks.StatusCleaned && policy != string(tasks.DeleteByExternalOwner) {
		return "账本仍保留媒体引用，但文件路径当前未找到；需要核对路径或外部删除记录。"
	}
	if record.Status == tasks.StatusCleanupPending {
		if record.NextCleanupAt.After(now) {
			if reason := strings.TrimSpace(redactLocalPaths(record.Error)); reason != "" {
				return "清理失败，等待重试：" + reason
			}
			return "清理失败，等待下次重试。"
		}
		return "清理已获准，Janitor 正在等待执行或重试。"
	}
	if policy == string(tasks.DeleteByExternalOwner) {
		if presence == "missing" {
			return "文件路径当前未找到；外部录制器没有回报实际清理时间。"
		}
		return "由外部录制器负责清理；GotoBot 没有该来源的预计清理时间或清理结果回报。"
	}
	if record.UncertainDeliveryCount() > 0 {
		return "交付回执不确定，按安全规则保留媒体。"
	}
	if record.PendingDeliveryCount() > 0 {
		return "仍有交付正在处理，当前不能清理。"
	}
	if record.FailedDeliveryCount() > 0 {
		return "存在失败交付，媒体保留以便重试或人工核对。"
	}
	if record.SuccessfulDeliveryCount() == 0 && presence != "missing" {
		return "尚无成功交付回执，媒体继续保留。"
	}
	if record.CleanupAfter.IsZero() {
		return "没有保存清理期限，无法计算预计时间。"
	}
	if record.CleanupAfter.After(now) {
		return "媒体仍在保留期内。"
	}
	return "清理期限已到；等待 Janitor 执行安全检查。"
}

func viewHasTarget(view TaskView, filter string) bool {
	for _, delivery := range view.Deliveries {
		if strings.Contains(strings.ToLower(strings.Join([]string{delivery.TargetID, delivery.DisplayName, delivery.Username, strconv.FormatInt(delivery.TelegramID, 10)}, " ")), filter) {
			return true
		}
	}
	return false
}

func redactLocalPaths(value string) string {
	value = windowsAbsolutePath.ReplaceAllString(value, "[本地路径已隐藏]")
	value = unixAbsolutePath.ReplaceAllStringFunc(value, func(match string) string {
		if strings.HasPrefix(match, "/") {
			return "[本地路径已隐藏]"
		}
		return match[:1] + "[本地路径已隐藏]"
	})
	if len([]rune(value)) > 500 {
		value = string([]rune(value)[:500]) + "…"
	}
	return value
}

func (d *Dashboard) issueCSRF(w http.ResponseWriter, r *http.Request) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := time.Now().UTC()
	expires := now.Add(csrfLifetime)
	d.csrfMu.Lock()
	for old, until := range d.csrf {
		if !until.After(now) {
			delete(d.csrf, old)
		}
	}
	evictOldestTimeMap(d.csrf, maxCSRFTokens)
	d.csrf[token] = expires
	d.csrfMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		SameSite: http.SameSiteStrictMode,
		Secure:   requestIsHTTPS(r),
	})
	return token, nil
}

func (d *Dashboard) requireAdminWrite(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	parsed, err := url.Parse(origin)
	if err != nil || origin == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || !sameHost(parsed.Host, r.Host) {
		http.Error(w, "Cross-origin administrator write rejected", http.StatusForbidden)
		return false
	}
	cookie, err := r.Cookie(csrfCookieName)
	if err != nil || cookie.Value == "" {
		http.Error(w, "CSRF token required", http.StatusForbidden)
		return false
	}
	header := r.Header.Get("X-CSRF-Token")
	if header == "" || subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 {
		http.Error(w, "CSRF token rejected", http.StatusForbidden)
		return false
	}
	d.csrfMu.Lock()
	expires, found := d.csrf[cookie.Value]
	if found && !expires.After(time.Now().UTC()) {
		delete(d.csrf, cookie.Value)
		found = false
	}
	d.csrfMu.Unlock()
	if !found {
		http.Error(w, "CSRF token expired", http.StatusForbidden)
		return false
	}
	return true
}

func sameHost(left, right string) bool {
	left = strings.ToLower(strings.TrimSpace(left))
	right = strings.ToLower(strings.TrimSpace(right))
	return left != "" && subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, value any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func queryLimit(r *http.Request, fallback, maximum int) int {
	value, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	if err != nil || value <= 0 {
		return fallback
	}
	if value > maximum {
		return maximum
	}
	return value
}

func writeJSON(w http.ResponseWriter, value any, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// SetMCPPriorityPath wires the existing shared transfer priority file at startup.
func (d *Dashboard) SetMCPPriorityPath(path string) { d.mcpPriorityPath = strings.TrimSpace(path) }

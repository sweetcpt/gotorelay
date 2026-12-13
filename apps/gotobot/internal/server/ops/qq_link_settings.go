package ops

import (
	"gotobot/internal/media"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery/qqlink"
)

const qqGatewayStatusFreshness = 2 * time.Minute

// QQLinkSettingsStore edits the existing QQ LINK runtime file. It exposes only
// a credential-presence bit and never returns the stored client secret.
type QQLinkSettingsStore struct {
	configPath                 string
	statusPath                 string
	collectorSourcesConfigured bool
	loadedDigest               string
	mu                         sync.Mutex
}

type QQLinkTargetView struct {
	ID          string              `json:"id"`
	GroupNumber string              `json:"group_number,omitempty"`
	Bound       bool                `json:"bound"`
	Enabled     bool                `json:"enabled"`
	SourceRooms map[string][]string `json:"source_rooms"`
	BaselineIDs map[string]string   `json:"baseline_ids,omitempty"`
	NotBefore   time.Time           `json:"not_before,omitempty"`
	BoundAt     time.Time           `json:"bound_at,omitempty"`
}

type QQLinkRuntimeView struct {
	State                 string          `json:"state"`
	ObservedAt            time.Time       `json:"observed_at,omitempty"`
	HeartbeatAt           time.Time       `json:"heartbeat_ack_at,omitempty"`
	ActiveAllowed         *bool           `json:"active_allowed,omitempty"`
	ActiveAllowedByGroup  map[string]bool `json:"active_allowed_by_group,omitempty"`
	LastError             string          `json:"last_error,omitempty"`
	CollectorSourcesReady bool            `json:"collector_sources_configured"`
}

type QQLinkSettingsView struct {
	Configured            bool               `json:"configured"`
	Legacy                bool               `json:"legacy_single_group"`
	Enabled               bool               `json:"enabled"`
	AppID                 string             `json:"app_id,omitempty"`
	SecretConfigured      bool               `json:"secret_configured"`
	Targets               []QQLinkTargetView `json:"targets"`
	Runtime               QQLinkRuntimeView  `json:"runtime"`
	RestartRequired       bool               `json:"restart_required"`
	ChangesRequireRestart bool               `json:"changes_require_restart"`
	UpdatedAt             time.Time          `json:"updated_at,omitempty"`
}

type QQLinkSettingsUpdate struct {
	Enabled      *bool                `json:"enabled,omitempty"`
	AppID        *string              `json:"app_id,omitempty"`
	ClientSecret string               `json:"client_secret,omitempty"`
	Targets      []QQLinkTargetUpdate `json:"targets,omitempty"`
}

type QQLinkRoomUpdate struct {
	Platform string   `json:"platform"`
	Room     string   `json:"room"`
	GroupIDs []string `json:"group_ids"`
}

// UpdateRoom modifies just one source across eligible existing groups. New
// associations get a per-room cutoff, leaving group-wide history untouched.
func (s *QQLinkSettingsStore) UpdateRoom(req QQLinkRoomUpdate) (QQLinkSettingsView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	qqlink.ConfigWriteMu.Lock()
	defer qqlink.ConfigWriteMu.Unlock()
	if req.GroupIDs == nil {
		return QQLinkSettingsView{}, errors.New("QQ group selection is required")
	}
	platform, room := strings.TrimSpace(req.Platform), strings.TrimSpace(req.Room)
	if _, err := normalizeQQRooms(map[string][]string{platform: {room}}); err != nil {
		return QQLinkSettingsView{}, err
	}
	selected := map[string]bool{}
	for _, id := range req.GroupIDs {
		id = strings.TrimSpace(id)
		if id == "" || selected[id] {
			return QQLinkSettingsView{}, errors.New("invalid or duplicate QQ group")
		}
		selected[id] = true
	}
	data, err := media.ReadBoundedFile(s.configPath, media.MaxMetadataFileBytes)
	if err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is unreadable")
	}
	var cfg qqlink.Config
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &cfg) != nil || json.Unmarshal(data, &root) != nil || root == nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is invalid")
	}
	if len(cfg.Groups) == 0 {
		return QQLinkSettingsView{}, errors.New("QQ legacy single-group configuration is not supported here")
	}
	var groups []map[string]json.RawMessage
	if json.Unmarshal(root["groups"], &groups) != nil || len(groups) != len(cfg.Groups) {
		return QQLinkSettingsView{}, errors.New("QQ target groups are invalid")
	}
	now, changed := time.Now().UTC(), false
	for i := range cfg.Groups {
		target := &cfg.Groups[i]
		id := strings.TrimSpace(target.ID)
		if id == "" {
			id = strings.TrimSpace(target.GroupNumber)
		}
		if !target.Enabled || strings.TrimSpace(target.Group) == "" {
			continue
		}
		want := selected[id]
		delete(selected, id)
		rooms := cloneQQRooms(target.Rooms)
		found := false
		for _, existing := range rooms[platform] {
			if existing == room {
				found = true
			}
		}
		if found == want {
			continue
		}
		changed = true
		if want {
			rooms[platform] = append(rooms[platform], room)
			if target.SourceNotBefore == nil {
				target.SourceNotBefore = map[string]time.Time{}
			}
			target.SourceNotBefore[platform+":"+room] = now
			if err := setQQConfigField(groups[i], "source_not_before", target.SourceNotBefore); err != nil {
				return QQLinkSettingsView{}, err
			}
		} else {
			next := make([]string, 0, len(rooms[platform]))
			for _, existing := range rooms[platform] {
				if existing != room {
					next = append(next, existing)
				}
			}
			if len(next) == 0 {
				delete(rooms, platform)
			} else {
				rooms[platform] = next
			}
		}
		target.Rooms = rooms
		if err := setQQConfigField(groups[i], "source_rooms", rooms); err != nil {
			return QQLinkSettingsView{}, err
		}
	}
	if len(selected) > 0 {
		return QQLinkSettingsView{}, errors.New("QQ group is missing, disabled or unbound")
	}
	if !changed {
		return s.readLocked()
	}
	if err := validateQQRoomSettings(cfg); err != nil {
		return QQLinkSettingsView{}, err
	}
	if err := qqlink.ValidateConfig(cfg); err != nil {
		return QQLinkSettingsView{}, err
	}
	encoded, err := json.Marshal(groups)
	if err != nil {
		return QQLinkSettingsView{}, err
	}
	root["groups"] = encoded
	updated, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return QQLinkSettingsView{}, err
	}
	if err := qqlink.DurableWrite(s.configPath, updated); err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be saved")
	}
	return s.readLocked()
}

func (d *Dashboard) qqLinkRoomAPI(w http.ResponseWriter, r *http.Request) {
	if d.qqLink == nil {
		http.Error(w, "QQ LINK settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var req QQLinkRoomUpdate
	if err := decodeJSON(w, r, &req); err != nil {
		http.Error(w, "invalid QQ room settings", http.StatusBadRequest)
		return
	}
	view, err := d.qqLink.UpdateRoom(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, view, http.StatusOK)
}

type QQLinkTargetUpdate struct {
	ID             string              `json:"id"`
	Enabled        *bool               `json:"enabled,omitempty"`
	SourceRooms    map[string][]string `json:"source_rooms,omitempty"`
	BaselineIDs    map[string]string   `json:"baseline_ids,omitempty"`
	NotBefore      *time.Time          `json:"not_before,omitempty"`
	ClearNotBefore bool                `json:"clear_not_before,omitempty"`
}

func NewQQLinkSettingsStore(configPath string, collectorSourcesConfigured bool) (*QQLinkSettingsStore, error) {
	configPath = strings.TrimSpace(configPath)
	if configPath == "" {
		return nil, errors.New("QQ LINK configuration path is required")
	}
	store := &QQLinkSettingsStore{
		configPath:                 filepath.Clean(configPath),
		statusPath:                 filepath.Join(filepath.Dir(filepath.Clean(configPath)), "gateway-status.json"),
		collectorSourcesConfigured: collectorSourcesConfigured,
	}
	digest, err := qqConfigDigest(store.configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("QQ LINK configuration is unreadable")
	}
	store.loadedDigest = digest
	return store, nil
}

func (s *QQLinkSettingsStore) Read() (QQLinkSettingsView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked()
}

// MarkRuntimeLoaded establishes the config snapshot the QQ runtime actually
// accepted after its startup initialization has persisted any first-run state.
func (s *QQLinkSettingsStore) MarkRuntimeLoaded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if digest, err := qqConfigDigest(s.configPath); err == nil {
		s.loadedDigest = digest
	}
}

func (s *QQLinkSettingsStore) Update(update QQLinkSettingsUpdate) (QQLinkSettingsView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	qqlink.ConfigWriteMu.Lock()
	defer qqlink.ConfigWriteMu.Unlock()

	data, err := media.ReadBoundedFile(s.configPath, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is not initialized")
	}
	if err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is unreadable")
	}
	var cfg qqlink.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is invalid")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is invalid")
	}
	if raw == nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is invalid")
	}

	if update.Enabled != nil {
		cfg.Enabled = *update.Enabled
		if err := setQQConfigField(raw, "enabled", cfg.Enabled); err != nil {
			return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be encoded")
		}
	}
	if update.AppID != nil {
		cfg.AppID = strings.TrimSpace(*update.AppID)
		if err := setQQConfigField(raw, "app_id", cfg.AppID); err != nil {
			return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be encoded")
		}
	}
	if update.ClientSecret != "" {
		cfg.Secret = strings.TrimSpace(update.ClientSecret)
		if cfg.Secret == "" {
			return QQLinkSettingsView{}, errors.New("replacement QQ client secret cannot be blank")
		}
		if err := setQQConfigField(raw, "client_secret", cfg.Secret); err != nil {
			return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be encoded")
		}
	}
	if len(update.Targets) > 0 {
		if len(cfg.Groups) == 0 {
			if len(update.Targets) != 1 {
				return QQLinkSettingsView{}, errors.New("legacy QQ configuration accepts one target")
			}
			legacyID := strings.TrimSpace(cfg.TargetGroupNumber)
			if legacyID == "" {
				legacyID = "legacy"
			}
			if err := updateLegacyQQTarget(raw, &cfg, update.Targets[0], legacyID); err != nil {
				return QQLinkSettingsView{}, err
			}
		} else if err := updateQQGroups(raw, &cfg, update.Targets); err != nil {
			return QQLinkSettingsView{}, err
		}
	}
	if err := validateQQRoomSettings(cfg); err != nil {
		return QQLinkSettingsView{}, err
	}
	if cfg.Enabled {
		if err := qqlink.ValidateConfig(cfg); err != nil {
			return QQLinkSettingsView{}, err
		}
	}

	updated, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be encoded")
	}
	if err := qqlink.DurableWrite(s.configPath, updated); err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration could not be saved")
	}
	return s.readLocked()
}

func (d *Dashboard) qqLinkSettingsAPI(w http.ResponseWriter, r *http.Request) {
	if d.qqLink == nil {
		http.Error(w, "QQ LINK settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		view, err := d.qqLink.Read()
		if err != nil {
			http.Error(w, "QQ LINK settings could not be read", http.StatusInternalServerError)
			return
		}
		writeJSON(w, view, http.StatusOK)
	case http.MethodPut:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var update QQLinkSettingsUpdate
		if err := decodeJSON(w, r, &update); err != nil {
			http.Error(w, "invalid QQ LINK settings", http.StatusBadRequest)
			return
		}
		view, err := d.qqLink.Update(update)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "could not be saved") || strings.Contains(err.Error(), "unreadable") {
				status = http.StatusInternalServerError
			}
			http.Error(w, err.Error(), status)
			return
		}
		writeJSON(w, view, http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *QQLinkSettingsStore) readLocked() (QQLinkSettingsView, error) {
	view := QQLinkSettingsView{
		Targets:               []QQLinkTargetView{},
		Runtime:               QQLinkRuntimeView{State: "unknown", CollectorSourcesReady: s.collectorSourcesConfigured},
		ChangesRequireRestart: true,
	}
	data, err := media.ReadBoundedFile(s.configPath, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		view.Runtime.State = "disabled"
		return view, nil
	}
	if err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is unreadable")
	}
	var cfg qqlink.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return QQLinkSettingsView{}, errors.New("QQ LINK configuration is invalid")
	}
	info, statErr := os.Stat(s.configPath)
	if statErr == nil {
		view.UpdatedAt = info.ModTime().UTC()
	}
	digest := sha256.Sum256(data)
	view.RestartRequired = s.loadedDigest != hex.EncodeToString(digest[:])
	view.Configured = true
	view.Legacy = len(cfg.Groups) == 0
	view.Enabled = cfg.Enabled
	view.AppID = cfg.AppID
	view.SecretConfigured = strings.TrimSpace(cfg.Secret) != ""
	if view.Legacy {
		id := strings.TrimSpace(cfg.TargetGroupNumber)
		if id == "" {
			id = "legacy"
		}
		view.Targets = append(view.Targets, QQLinkTargetView{
			ID: id, GroupNumber: cfg.TargetGroupNumber, Bound: strings.TrimSpace(cfg.Group) != "",
			Enabled: cfg.Enabled, SourceRooms: cloneQQRooms(cfg.Rooms),
			BaselineIDs: cloneQQBaselines(cfg.Baselines), NotBefore: cfg.NotBefore,
		})
	} else {
		for _, target := range cfg.Groups {
			id := strings.TrimSpace(target.ID)
			if id == "" {
				id = strings.TrimSpace(target.GroupNumber)
			}
			view.Targets = append(view.Targets, QQLinkTargetView{
				ID: id, GroupNumber: target.GroupNumber, Bound: strings.TrimSpace(target.Group) != "",
				Enabled: target.Enabled, SourceRooms: cloneQQRooms(target.Rooms),
				BaselineIDs: cloneQQBaselines(target.Baselines), NotBefore: target.NotBefore, BoundAt: target.BoundAt,
			})
		}
	}
	view.Runtime = s.readRuntime(cfg, time.Now().UTC())
	return view, nil
}

func (s *QQLinkSettingsStore) readRuntime(cfg qqlink.Config, now time.Time) QQLinkRuntimeView {
	view := QQLinkRuntimeView{State: "unknown", CollectorSourcesReady: s.collectorSourcesConfigured}
	if !cfg.Enabled {
		view.State = "disabled"
		return view
	}
	if !s.collectorSourcesConfigured {
		view.State = "not_started"
		return view
	}
	data, err := media.ReadBoundedFile(s.statusPath, media.MaxMetadataFileBytes)
	if err != nil {
		return view
	}
	var status struct {
		Connected            bool            `json:"connected"`
		HeartbeatAt          time.Time       `json:"heartbeat_ack_at"`
		ActiveAllowed        *bool           `json:"active_allowed,omitempty"`
		ActiveAllowedByGroup map[string]bool `json:"active_allowed_by_group,omitempty"`
		Error                string          `json:"last_error,omitempty"`
	}
	if json.Unmarshal(data, &status) != nil {
		return view
	}
	info, err := os.Stat(s.statusPath)
	if err != nil {
		return view
	}
	view.ObservedAt = info.ModTime().UTC()
	view.HeartbeatAt = status.HeartbeatAt
	view.ActiveAllowed = status.ActiveAllowed
	view.ActiveAllowedByGroup = status.ActiveAllowedByGroup
	statusFresh := timestampWithinFreshness(now, info.ModTime())
	heartbeatFresh := !status.HeartbeatAt.IsZero() && timestampWithinFreshness(now, status.HeartbeatAt)
	if status.Connected && heartbeatFresh && statusFresh {
		view.State = "connected"
	} else if !status.Connected && statusFresh {
		view.State = "disconnected"
	} else {
		view.State = "unknown"
	}
	view.LastError = redactQQSecret(status.Error, cfg.Secret)
	return view
}

func timestampWithinFreshness(now, observed time.Time) bool {
	age := now.Sub(observed)
	return age >= 0 && age <= qqGatewayStatusFreshness
}

func updateLegacyQQTarget(raw map[string]json.RawMessage, cfg *qqlink.Config, update QQLinkTargetUpdate, legacyID string) error {
	if strings.TrimSpace(update.ID) != legacyID {
		return errors.New("QQ target was not found")
	}
	if update.SourceRooms != nil {
		rooms, err := normalizeQQRooms(update.SourceRooms)
		if err != nil {
			return err
		}
		cfg.Rooms = rooms
		if err := setQQConfigField(raw, "source_rooms", rooms); err != nil {
			return errors.New("QQ LINK configuration could not be encoded")
		}
	}
	if update.BaselineIDs != nil {
		baselines, err := normalizeQQBaselines(update.BaselineIDs)
		if err != nil {
			return err
		}
		cfg.Baselines = baselines
		if err := setQQConfigField(raw, "baseline_ids", baselines); err != nil {
			return errors.New("QQ LINK configuration could not be encoded")
		}
	}
	if update.ClearNotBefore {
		cfg.NotBefore = time.Time{}
		if err := setQQTimeField(raw, "not_before", cfg.NotBefore); err != nil {
			return errors.New("QQ LINK configuration could not be encoded")
		}
	} else if update.NotBefore != nil {
		cfg.NotBefore = update.NotBefore.UTC()
		if err := setQQTimeField(raw, "not_before", cfg.NotBefore); err != nil {
			return errors.New("QQ LINK configuration could not be encoded")
		}
	}
	return nil
}

func updateQQGroups(raw map[string]json.RawMessage, cfg *qqlink.Config, updates []QQLinkTargetUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	var rawGroups []map[string]json.RawMessage
	if err := json.Unmarshal(raw["groups"], &rawGroups); err != nil || len(rawGroups) != len(cfg.Groups) {
		return errors.New("QQ target groups are invalid")
	}
	indexes := make(map[string]int, len(cfg.Groups))
	for i, target := range cfg.Groups {
		id := strings.TrimSpace(target.ID)
		if id == "" {
			id = strings.TrimSpace(target.GroupNumber)
		}
		indexes[id] = i
	}
	seen := make(map[string]struct{}, len(updates))
	for _, update := range updates {
		id := strings.TrimSpace(update.ID)
		index, ok := indexes[id]
		if !ok {
			return errors.New("QQ target was not found")
		}
		if _, duplicate := seen[id]; duplicate {
			return errors.New("duplicate QQ target update")
		}
		seen[id] = struct{}{}
		target := &cfg.Groups[index]
		group := rawGroups[index]
		if update.Enabled != nil {
			target.Enabled = *update.Enabled
			if err := setQQConfigField(group, "enabled", target.Enabled); err != nil {
				return errors.New("QQ LINK configuration could not be encoded")
			}
		}
		if update.SourceRooms != nil {
			rooms, err := normalizeQQRooms(update.SourceRooms)
			if err != nil {
				return err
			}
			target.Rooms = rooms
			if err := setQQConfigField(group, "source_rooms", rooms); err != nil {
				return errors.New("QQ LINK configuration could not be encoded")
			}
		}
		if update.BaselineIDs != nil {
			baselines, err := normalizeQQBaselines(update.BaselineIDs)
			if err != nil {
				return err
			}
			target.Baselines = baselines
			if err := setQQConfigField(group, "baseline_ids", baselines); err != nil {
				return errors.New("QQ LINK configuration could not be encoded")
			}
		}
		if update.ClearNotBefore {
			target.NotBefore = time.Time{}
			if err := setQQTimeField(group, "not_before", target.NotBefore); err != nil {
				return errors.New("QQ LINK configuration could not be encoded")
			}
		} else if update.NotBefore != nil {
			target.NotBefore = update.NotBefore.UTC()
			if err := setQQTimeField(group, "not_before", target.NotBefore); err != nil {
				return errors.New("QQ LINK configuration could not be encoded")
			}
		}
	}
	encoded, err := json.Marshal(rawGroups)
	if err != nil {
		return errors.New("QQ LINK configuration could not be encoded")
	}
	raw["groups"] = encoded
	return nil
}

func validateQQRoomSettings(cfg qqlink.Config) error {
	if len(cfg.Groups) == 0 {
		if _, err := normalizeQQRooms(cfg.Rooms); err != nil {
			return err
		}
		if _, err := normalizeQQBaselines(cfg.Baselines); err != nil {
			return err
		}
		return nil
	}
	for _, target := range cfg.Groups {
		if _, err := normalizeQQRooms(target.Rooms); err != nil {
			return err
		}
		if _, err := normalizeQQBaselines(target.Baselines); err != nil {
			return err
		}
	}
	return nil
}

func normalizeQQRooms(rooms map[string][]string) (map[string][]string, error) {
	result := make(map[string][]string, len(rooms))
	for platform, values := range rooms {
		platform = strings.TrimSpace(platform)
		if platform != "joylink" && platform != "melink" {
			return nil, errors.New("QQ source rooms may only use joylink or melink")
		}
		seen := make(map[string]struct{}, len(values))
		for _, raw := range values {
			room := strings.TrimSpace(raw)
			if room == "" || len(room) > 80 || strings.ContainsAny(room, "\r\n\x00") {
				return nil, errors.New("QQ source room identifier is invalid")
			}
			if _, ok := seen[room]; ok {
				continue
			}
			seen[room] = struct{}{}
			result[platform] = append(result[platform], room)
		}
	}
	return result, nil
}

func normalizeQQBaselines(baselines map[string]string) (map[string]string, error) {
	result := make(map[string]string, len(baselines))
	for key, value := range baselines {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !strings.Contains(key, ":") || len(key) > 128 || strings.ContainsAny(key+value, "\r\n\x00") {
			return nil, errors.New("QQ source baseline is invalid")
		}
		if value != "" {
			id, err := strconv.ParseUint(value, 10, 64)
			if err != nil || id == 0 {
				return nil, errors.New("QQ source baseline must be a positive numeric ID")
			}
		}
		result[key] = value
	}
	return result, nil
}

func setQQConfigField(fields map[string]json.RawMessage, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	fields[key] = data
	return nil
}

func setQQTimeField(fields map[string]json.RawMessage, key string, value time.Time) error {
	if value.IsZero() {
		delete(fields, key)
		return nil
	}
	return setQQConfigField(fields, key, value.UTC())
}

func cloneQQRooms(rooms map[string][]string) map[string][]string {
	result := make(map[string][]string, len(rooms))
	for platform, values := range rooms {
		result[platform] = append([]string(nil), values...)
	}
	return result
}

func cloneQQBaselines(baselines map[string]string) map[string]string {
	result := make(map[string]string, len(baselines))
	for key, value := range baselines {
		result[key] = value
	}
	return result
}

func qqConfigDigest(path string) (string, error) {
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func redactQQSecret(value, secret string) string {
	value = strings.TrimSpace(value)
	if secret != "" {
		value = strings.ReplaceAll(value, secret, "[redacted]")
	}
	if len(value) > 240 {
		value = value[:240]
	}
	return value
}

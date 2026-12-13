// Package ops contains the dashboard-facing configuration stores and runtime
// routing adapters used by GotoBot. This file owns the Streamlink source model:
// it validates browser input, persists recorder configuration atomically,
// exposes only credential-safe views, and reads recorder status for the UI.
package ops

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media/processrun"
)

const streamlinkConfigSchemaVersion = 1

var (
	streamlinkIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
	ErrStreamlinkTargetExists   = errors.New("Streamlink target already exists")
)

// StreamlinkTarget is one generic live source handled by Streamlink. It stores
// only an opaque credential-profile name. Cookie files, passwords and plugin
// secrets remain in the recorder's protected profile directory.
type StreamlinkTarget struct {
	ID                      string    `json:"id"`
	DisplayName             string    `json:"display_name"`
	URL                     string    `json:"url"`
	Quality                 string    `json:"quality"`
	Enabled                 bool      `json:"enabled"`
	RecordOnce              bool      `json:"record_once"`
	RemuxToMP4              bool      `json:"remux_to_mp4"`
	DeleteAfterDelivery     bool      `json:"delete_after_delivery"`
	RetryStreamsSeconds     int       `json:"retry_streams_seconds"`
	RetryOpenAttempts       int       `json:"retry_open_attempts"`
	NiconicoTimeshiftOffset string    `json:"niconico_timeshift_offset,omitempty"`
	AuthProfile             string    `json:"auth_profile,omitempty"`
	UpdatedAt               time.Time `json:"updated_at"`
}

// StreamlinkConfig is shared by the dashboard and the real recorder service.
// Runtime-only paths are intentionally not returned to the browser.
type StreamlinkConfig struct {
	SchemaVersion       int                         `json:"schema_version"`
	Enabled             bool                        `json:"enabled"`
	PollIntervalSeconds int                         `json:"poll_interval_seconds"`
	MaxConcurrent       int                         `json:"max_concurrent"`
	StreamlinkPath      string                      `json:"streamlink_path,omitempty"`
	FFmpegPath          string                      `json:"ffmpeg_path,omitempty"`
	OutputDir           string                      `json:"output_dir,omitempty"`
	StateFile           string                      `json:"state_file,omitempty"`
	ProfileDir          string                      `json:"profile_dir,omitempty"`
	TGBotConfigFile     string                      `json:"tgbot_config_file,omitempty"`
	ForwardURL          string                      `json:"forward_url,omitempty"`
	Targets             map[string]StreamlinkTarget `json:"targets"`
}

// StreamlinkConfigView is the API-safe projection.
type StreamlinkConfigView struct {
	Enabled             bool               `json:"enabled"`
	PollIntervalSeconds int                `json:"poll_interval_seconds"`
	MaxConcurrent       int                `json:"max_concurrent"`
	Targets             []StreamlinkTarget `json:"targets"`
	Status              StreamlinkStatus   `json:"status"`
	UpdatedAt           time.Time          `json:"updated_at,omitempty"`
}

// StreamlinkTargetStatus is the recorder-produced runtime state for one target.
// It is read-only from the dashboard perspective and intentionally contains no
// authentication profile contents or command-line arguments.
type StreamlinkTargetStatus struct {
	TargetID          string    `json:"target_id"`
	State             string    `json:"state"`
	PID               int       `json:"pid,omitempty"`
	StartedAt         time.Time `json:"started_at,omitempty"`
	LastCheckedAt     time.Time `json:"last_checked_at,omitempty"`
	LastFinishedAt    time.Time `json:"last_finished_at,omitempty"`
	LastError         string    `json:"last_error,omitempty"`
	OutputName        string    `json:"output_name,omitempty"`
	CompletedRevision string    `json:"completed_revision,omitempty"`
	SourceDisposition string    `json:"source_disposition,omitempty"`
	RetainedReason    string    `json:"retained_reason,omitempty"`
	CleanupState      string    `json:"cleanup_state,omitempty"`
	CleanupAt         string    `json:"cleanup_at,omitempty"`
	NextCleanupAt     string    `json:"next_cleanup_at,omitempty"`
	CleanupAttempts   int       `json:"cleanup_attempts,omitempty"`
}

// StreamlinkStatus is the persisted status snapshot written by
// streamlink-recorder/recorder.py. Unknown or unreadable status files are
// treated as an empty snapshot so the configuration UI remains available.
type StreamlinkStatus struct {
	Version   int                               `json:"version"`
	UpdatedAt time.Time                         `json:"updated_at,omitempty"`
	Targets   map[string]StreamlinkTargetStatus `json:"targets,omitempty"`
}

// StreamlinkCleanupReceipt is the path-free cleanup projection associated with
// one Telegram task. It deliberately omits the recorder's private media path
// and source identity snapshot.
type StreamlinkCleanupReceipt struct {
	TaskID          string
	CleanupState    string
	CleanupAt       string
	NextCleanupAt   string
	CleanupAttempts int
	LastError       string
	RetainedReason  string
}

// StreamlinkTargetStore serializes access to the recorder configuration and
// combines it with the recorder-owned status file. All writes replace the JSON
// file atomically through saveJSON; callers never mutate the on-disk object in
// place.
type StreamlinkTargetStore struct {
	native     *StreamlinkStatus
	path       string
	statusPath string
	mu         sync.Mutex
}

// NewStreamlinkTargetStore opens or creates the Streamlink configuration. The
// optional statusPath overrides the state_file stored in the config, which is
// useful for tests and staged deployments.
func NewStreamlinkTargetStore(path, statusPath string) (*StreamlinkTargetStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("Streamlink config path is required")
	}
	store := &StreamlinkTargetStore{path: filepath.Clean(path), statusPath: cleanOptionalPath(statusPath)}
	if _, err := os.Stat(store.path); os.IsNotExist(err) {
		cfg := defaultStreamlinkConfig(store.path)
		if err := saveJSON(store.path, cfg); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if _, err := store.readLocked(); err != nil {
		return nil, err
	}
	return store, nil
}

func defaultStreamlinkConfig(path string) StreamlinkConfig {
	base := filepath.Dir(path)
	return StreamlinkConfig{
		SchemaVersion:       streamlinkConfigSchemaVersion,
		Enabled:             true,
		PollIntervalSeconds: 15,
		MaxConcurrent:       3,
		StreamlinkPath:      filepath.Join(base, "venv", "bin", "streamlink"),
		FFmpegPath:          "/usr/bin/ffmpeg",
		OutputDir:           filepath.Join(base, "recordings"),
		StateFile:           filepath.Join(base, "state.json"),
		ProfileDir:          filepath.Join(base, "profiles"),
		TGBotConfigFile:     gotorelayConfigPath(),
		ForwardURL:          "http://127.0.0.1:8765/forward?sync=true",
		Targets:             map[string]StreamlinkTarget{},
	}
}

// gotorelayConfigPath follows the same contract as the Python components:
// explicit override, then the unified data root, then the legacy production path.
func gotorelayConfigPath() string {
	if explicit := strings.TrimSpace(os.Getenv("GOTORELAY_GOTOBOT_CONFIG")); explicit != "" {
		return explicit
	}
	if root := strings.TrimSpace(os.Getenv("GOTORELAY_DATA_DIR")); root != "" {
		return filepath.Join(root, "config", "config.yaml")
	}
	return "/opt/tg-bot-go/config.yaml"
}

// Read returns the credential-safe configuration projection plus current
// recorder state. Runtime executable paths and profile directories are omitted.
func (s *StreamlinkTargetStore) Read() (StreamlinkConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkConfigView{}, err
	}
	status := s.readStatusLocked(cfg)
	out := StreamlinkConfigView{
		Enabled:             cfg.Enabled,
		PollIntervalSeconds: cfg.PollIntervalSeconds,
		MaxConcurrent:       cfg.MaxConcurrent,
		Status:              status,
	}
	for _, target := range cfg.Targets {
		out.Targets = append(out.Targets, target)
		if target.UpdatedAt.After(out.UpdatedAt) {
			out.UpdatedAt = target.UpdatedAt
		}
	}
	sort.Slice(out.Targets, func(i, j int) bool {
		if out.Targets[i].DisplayName == out.Targets[j].DisplayName {
			return out.Targets[i].ID < out.Targets[j].ID
		}
		return out.Targets[i].DisplayName < out.Targets[j].DisplayName
	})
	return out, nil
}

// Targets returns a display-sorted copy of configured recording targets.
func (s *StreamlinkTargetStore) Targets() ([]StreamlinkTarget, error) {
	view, err := s.Read()
	if err != nil {
		return nil, err
	}
	return view.Targets, nil
}

// SetEnabled changes only the global recorder gate. New code should prefer
// Update when changing multiple runtime settings in one request.
func (s *StreamlinkTargetStore) SetEnabled(enabled bool) (StreamlinkConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkConfigView{}, err
	}
	cfg.Enabled = enabled
	if err := saveJSON(s.path, cfg); err != nil {
		return StreamlinkConfigView{}, err
	}
	return s.viewLocked(cfg), nil
}

func validateStreamlinkSettings(pollIntervalSeconds, maxConcurrent int) error {
	if pollIntervalSeconds < 5 || pollIntervalSeconds > 3600 {
		return fmt.Errorf("poll interval must be between 5 and 3600 seconds")
	}
	if maxConcurrent < 1 || maxConcurrent > 32 {
		return fmt.Errorf("max concurrent recordings must be between 1 and 32")
	}
	return nil
}

// Update applies all recorder runtime settings in one atomic file replacement.
// A failed save therefore cannot leave the UI enable switch and concurrency
// settings describing different revisions.
func (s *StreamlinkTargetStore) Update(enabled bool, pollIntervalSeconds, maxConcurrent int) (StreamlinkConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkConfigView{}, err
	}
	if err := validateStreamlinkSettings(pollIntervalSeconds, maxConcurrent); err != nil {
		return StreamlinkConfigView{}, err
	}
	cfg.Enabled = enabled
	cfg.PollIntervalSeconds = pollIntervalSeconds
	cfg.MaxConcurrent = maxConcurrent
	if err := saveJSON(s.path, cfg); err != nil {
		return StreamlinkConfigView{}, err
	}
	return s.viewLocked(cfg), nil
}

// UpdateSettings changes polling and concurrency without changing the global
// enabled state. It is kept for compatibility with older callers.
func (s *StreamlinkTargetStore) UpdateSettings(pollIntervalSeconds, maxConcurrent int) (StreamlinkConfigView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateSettingsLocked(pollIntervalSeconds, maxConcurrent)
}

func (s *StreamlinkTargetStore) updateSettingsLocked(pollIntervalSeconds, maxConcurrent int) (StreamlinkConfigView, error) {
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkConfigView{}, err
	}
	if err := validateStreamlinkSettings(pollIntervalSeconds, maxConcurrent); err != nil {
		return StreamlinkConfigView{}, err
	}
	cfg.PollIntervalSeconds = pollIntervalSeconds
	cfg.MaxConcurrent = maxConcurrent
	if err := saveJSON(s.path, cfg); err != nil {
		return StreamlinkConfigView{}, err
	}
	return s.viewLocked(cfg), nil
}

// Upsert validates and persists one target. AuthProfile is an opaque file stem;
// absolute paths and embedded cookie/password material are rejected by design.
func (s *StreamlinkTargetStore) Upsert(target StreamlinkTarget) (StreamlinkTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertLocked(target)
}

func (s *StreamlinkTargetStore) upsertLocked(target StreamlinkTarget) (StreamlinkTarget, error) {
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkTarget{}, err
	}
	target = normalizeStreamlinkTarget(target)
	if err := validateStreamlinkTarget(target); err != nil {
		return StreamlinkTarget{}, err
	}
	target.UpdatedAt = time.Now().UTC()
	cfg.Targets[target.ID] = target
	if err := saveJSON(s.path, cfg); err != nil {
		return StreamlinkTarget{}, err
	}
	return target, nil
}

// Create persists a new target without allowing an existing stable ID to be
// overwritten. The dashboard POST endpoint uses this collision-safe path;
// updates continue to use Upsert after resolving the existing target by ID.
func (s *StreamlinkTargetStore) Create(target StreamlinkTarget) (StreamlinkTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return StreamlinkTarget{}, err
	}
	target = normalizeStreamlinkTarget(target)
	if err := validateStreamlinkTarget(target); err != nil {
		return StreamlinkTarget{}, err
	}
	if _, exists := cfg.Targets[target.ID]; exists {
		return StreamlinkTarget{}, fmt.Errorf("%w: %s", ErrStreamlinkTargetExists, target.ID)
	}
	target.UpdatedAt = time.Now().UTC()
	cfg.Targets[target.ID] = target
	if err := saveJSON(s.path, cfg); err != nil {
		return StreamlinkTarget{}, err
	}
	return target, nil
}

// Delete removes an idle target. Active recordings and pending deliveries are
// protected because deleting them would orphan a media file or lose delivery.
func (s *StreamlinkTargetStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if _, found := cfg.Targets[id]; !found {
		return fmt.Errorf("Streamlink target %q not found", id)
	}
	status := s.readStatusLocked(cfg)
	if targetStatus, found := status.Targets[id]; found {
		state := strings.ToLower(strings.TrimSpace(targetStatus.State))
		if targetStatus.PID > 0 || state == "waiting_or_recording" || state == "waiting_delivery" || state == "delivery_failed" || state == "delivery_paused" {
			return fmt.Errorf("Streamlink target %q is active or has pending delivery", id)
		}
	}
	delete(cfg.Targets, id)
	return saveJSON(s.path, cfg)
}

func (s *StreamlinkTargetStore) readLocked() (StreamlinkConfig, error) {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return StreamlinkConfig{}, err
	}
	var cfg StreamlinkConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return StreamlinkConfig{}, err
	}
	defaults := defaultStreamlinkConfig(s.path)
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = streamlinkConfigSchemaVersion
	}
	if cfg.PollIntervalSeconds <= 0 {
		cfg.PollIntervalSeconds = defaults.PollIntervalSeconds
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = defaults.MaxConcurrent
	}
	if strings.TrimSpace(cfg.StreamlinkPath) == "" {
		cfg.StreamlinkPath = defaults.StreamlinkPath
	}
	if strings.TrimSpace(cfg.FFmpegPath) == "" {
		cfg.FFmpegPath = defaults.FFmpegPath
	}
	if strings.TrimSpace(cfg.OutputDir) == "" {
		cfg.OutputDir = defaults.OutputDir
	}
	if strings.TrimSpace(cfg.StateFile) == "" {
		cfg.StateFile = defaults.StateFile
	}
	if strings.TrimSpace(cfg.ProfileDir) == "" {
		cfg.ProfileDir = defaults.ProfileDir
	}
	if strings.TrimSpace(cfg.TGBotConfigFile) == "" {
		cfg.TGBotConfigFile = defaults.TGBotConfigFile
	}
	if strings.TrimSpace(cfg.ForwardURL) == "" {
		cfg.ForwardURL = defaults.ForwardURL
	}
	if cfg.Targets == nil {
		cfg.Targets = map[string]StreamlinkTarget{}
	}
	for id, target := range cfg.Targets {
		target.ID = firstNonEmpty(target.ID, id)
		target = normalizeStreamlinkTarget(target)
		cfg.Targets[id] = target
	}
	return cfg, nil
}

func (s *StreamlinkTargetStore) readStatusLocked(cfg StreamlinkConfig) StreamlinkStatus {
	if s.native != nil {
		return *s.native
	}
	path := s.statusPath
	if path == "" {
		path = cleanOptionalPath(cfg.StateFile)
	}
	if path == "" {
		return StreamlinkStatus{Targets: map[string]StreamlinkTargetStatus{}}
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return StreamlinkStatus{Targets: map[string]StreamlinkTargetStatus{}}
	}
	var status StreamlinkStatus
	if json.Unmarshal(data, &status) != nil || status.Targets == nil {
		status.Targets = map[string]StreamlinkTargetStatus{}
	}
	return status
}

func (s *StreamlinkTargetStore) CleanupReceipts() map[string]StreamlinkCleanupReceipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]StreamlinkCleanupReceipt)
	cfg, err := s.readLocked()
	if err != nil {
		return out
	}
	path := s.statusPath
	if path == "" {
		path = cleanOptionalPath(cfg.StateFile)
	}
	if path == "" {
		return out
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return out
	}
	var raw struct {
		DeliveryReceipts map[string]struct {
			TaskID          string `json:"task_id"`
			CleanupState    string `json:"cleanup_state"`
			CleanupAt       string `json:"cleanup_at"`
			NextCleanupAt   string `json:"next_cleanup_at"`
			CleanupAttempts int    `json:"cleanup_attempts"`
			LastError       string `json:"last_error"`
			RetainedReason  string `json:"retained_reason"`
		} `json:"delivery_receipts"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return out
	}
	for _, receipt := range raw.DeliveryReceipts {
		if strings.TrimSpace(receipt.TaskID) == "" {
			continue
		}
		out[receipt.TaskID] = StreamlinkCleanupReceipt{
			TaskID: receipt.TaskID, CleanupState: receipt.CleanupState,
			CleanupAt: receipt.CleanupAt, NextCleanupAt: receipt.NextCleanupAt,
			CleanupAttempts: receipt.CleanupAttempts,
			LastError:       redactLocalPaths(receipt.LastError), RetainedReason: redactLocalPaths(receipt.RetainedReason),
		}
	}
	return out
}

func (s *StreamlinkTargetStore) viewLocked(cfg StreamlinkConfig) StreamlinkConfigView {
	view := StreamlinkConfigView{Enabled: cfg.Enabled, PollIntervalSeconds: cfg.PollIntervalSeconds, MaxConcurrent: cfg.MaxConcurrent, Status: s.readStatusLocked(cfg)}
	for _, target := range cfg.Targets {
		view.Targets = append(view.Targets, target)
		if target.UpdatedAt.After(view.UpdatedAt) {
			view.UpdatedAt = target.UpdatedAt
		}
	}
	sort.Slice(view.Targets, func(i, j int) bool { return view.Targets[i].DisplayName < view.Targets[j].DisplayName })
	return view
}

func normalizeStreamlinkTarget(target StreamlinkTarget) StreamlinkTarget {
	target.ID = strings.TrimSpace(target.ID)
	target.DisplayName = strings.TrimSpace(target.DisplayName)
	target.URL = strings.TrimSpace(target.URL)
	target.Quality = strings.TrimSpace(target.Quality)
	if target.Quality == "" {
		target.Quality = "best"
	}
	if target.RetryStreamsSeconds <= 0 {
		target.RetryStreamsSeconds = 15
	}
	if target.RetryOpenAttempts <= 0 {
		target.RetryOpenAttempts = 5
	}
	target.NiconicoTimeshiftOffset = strings.TrimSpace(target.NiconicoTimeshiftOffset)
	target.AuthProfile = strings.TrimSpace(target.AuthProfile)
	return target
}

func validateStreamlinkTarget(target StreamlinkTarget) error {
	if !streamlinkIdentifierPattern.MatchString(target.ID) {
		return fmt.Errorf("target id must use letters, numbers, dot, underscore or dash")
	}
	if target.DisplayName == "" {
		return fmt.Errorf("display name is required")
	}
	if len(target.DisplayName) > 160 {
		return fmt.Errorf("display name is too long")
	}
	if len(target.URL) > 4096 {
		return fmt.Errorf("stream URL is too long")
	}
	parsed, err := url.Parse(target.URL)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("a valid absolute stream URL is required")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "hls", "hlsvariant", "dash":
	default:
		return fmt.Errorf("unsupported stream URL scheme %q", parsed.Scheme)
	}
	if strings.ContainsAny(target.Quality, "\r\n\x00") || len(target.Quality) > 128 {
		return fmt.Errorf("invalid stream quality")
	}
	if target.RetryStreamsSeconds < 1 || target.RetryStreamsSeconds > 3600 {
		return fmt.Errorf("retry streams interval must be between 1 and 3600 seconds")
	}
	if target.RetryOpenAttempts < 1 || target.RetryOpenAttempts > 100 {
		return fmt.Errorf("retry open attempts must be between 1 and 100")
	}
	if target.NiconicoTimeshiftOffset != "" && !validNiconicoTimeshiftOffset(target.NiconicoTimeshiftOffset) {
		return fmt.Errorf("NicoNico timeshift offset must use seconds, MM:SS, HH:MM:SS or forms such as 1h30m")
	}
	if target.AuthProfile != "" && !streamlinkIdentifierPattern.MatchString(target.AuthProfile) {
		return fmt.Errorf("auth profile must be an opaque profile name, not a file path")
	}
	return nil
}

func validNiconicoTimeshiftOffset(value string) bool {
	return media.ValidNiconicoTimeshiftOffset(value)
}

// StreamlinkProber checks executable availability and URL plugin support without
// invoking a shell. It intentionally does not load credential profiles.
type StreamlinkProber interface {
	Probe(context.Context, string) (StreamlinkProbeResult, error)
}

// StreamlinkProbeResult reports whether Streamlink can handle a URL. Message is
// bounded before it is returned to avoid exposing arbitrary subprocess output.
type StreamlinkProbeResult struct {
	Handled bool   `json:"handled"`
	Message string `json:"message"`
}

// ExecStreamlinkProber invokes Streamlink directly without a shell and without
// loading credential profiles. It is suitable for the dashboard verification
// endpoint but not for checking paid or authenticated playback rights.
type ExecStreamlinkProber struct {
	Path    string
	Timeout time.Duration
}

// Probe checks plugin support within a bounded timeout. Direct HLS/DASH URLs are
// accepted even when no site plugin matches.
func (p ExecStreamlinkProber) Probe(ctx context.Context, rawURL string) (StreamlinkProbeResult, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return StreamlinkProbeResult{}, fmt.Errorf("invalid URL")
	}
	path := strings.TrimSpace(p.Path)
	if path == "" {
		path = "streamlink"
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, commandErr := processrun.RunWithOptions(ctx, processrun.Options{
		CombinedOutput:   true,
		MaxCombinedBytes: 4096,
	}, path, "--no-config", "--can-handle-url-no-redirect", rawURL)
	if ctx.Err() != nil {
		return StreamlinkProbeResult{}, fmt.Errorf("Streamlink probe timed out")
	}
	message := strings.TrimSpace(result.Combined)
	if len(message) > 500 {
		message = message[:500]
	}
	if commandErr == nil {
		return StreamlinkProbeResult{Handled: true, Message: firstNonEmpty(message, "Streamlink plugin matched this URL")}, nil
	}
	// Direct HLS/DASH URLs do not always need a site plugin.
	scheme := strings.ToLower(parsed.Scheme)
	lowerPath := strings.ToLower(parsed.Path)
	if scheme == "hls" || scheme == "hlsvariant" || scheme == "dash" || strings.HasSuffix(lowerPath, ".m3u8") || strings.HasSuffix(lowerPath, ".mpd") {
		return StreamlinkProbeResult{Handled: true, Message: "direct HLS/DASH stream URL"}, nil
	}
	return StreamlinkProbeResult{Handled: false, Message: firstNonEmpty(message, "no built-in Streamlink plugin matched this URL")}, nil
}

// OutputDir returns the recorder-owned media root for the /forward allow-list.
func (s *StreamlinkTargetStore) OutputDir() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return "", err
	}
	return filepath.Clean(cfg.OutputDir), nil
}

// NativeSnapshot validates the complete revision before admitting any jobs.
// Keep credential profile paths out of the dashboard view.
func (s *StreamlinkTargetStore) NativeSnapshot() (StreamlinkConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.readLocked()
	if err != nil {
		return cfg, err
	}
	if cfg.SchemaVersion != 1 && cfg.SchemaVersion != 2 {
		return cfg, errors.New("unknown streamlink configuration version")
	}
	if err := validateStreamlinkSettings(cfg.PollIntervalSeconds, cfg.MaxConcurrent); err != nil {
		return cfg, err
	}
	seen := map[string]bool{}
	for key, t := range cfg.Targets {
		id := strings.ToLower(t.ID)
		if key != t.ID || seen[id] {
			return cfg, errors.New("ambiguous streamlink target identity")
		}
		seen[id] = true
		if err := validateStreamlinkTarget(t); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

// CheckLegacyJournal must run after obtaining the config lock. Never overwrite
// a private legacy journal with a dashboard projection.
func (s *StreamlinkTargetStore) CheckLegacyJournal(cfg StreamlinkConfig) (map[string]string, error) {
	completed := map[string]string{}
	for _, path := range []string{cfg.StateFile, s.statusPath} {
		if path == "" {
			continue
		}
		data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var state struct {
			Version  int                        `json:"version"`
			Pending  map[string]json.RawMessage `json:"pending_deliveries"`
			Receipts map[string]json.RawMessage `json:"delivery_receipts"`
			Targets  map[string]*struct {
				PID       int    `json:"pid"`
				State     string `json:"state"`
				Completed string `json:"completed_revision"`
			} `json:"targets"`
		}
		state.Pending = map[string]json.RawMessage{}
		state.Receipts = map[string]json.RawMessage{}
		state.Version = 1
		if json.Unmarshal(data, &state) != nil || state.Version < 1 || state.Version > 2 || state.Targets == nil || state.Pending == nil || state.Receipts == nil || len(state.Pending) > 0 {
			return nil, errors.New("legacy streamlink journal invalid or pending reconciliation")
		}
		for id, row := range state.Targets {
			if row == nil || row.PID != 0 || row.State == "recording" || row.State == "starting" {
				return nil, errors.New("legacy recording requires review")
			}
			if row.Completed != "" {
				rev, err := time.Parse(time.RFC3339Nano, row.Completed)
				if err != nil {
					return nil, errors.New("invalid legacy recording revision")
				}
				value := rev.UTC().Format(time.RFC3339Nano)
				if prev := completed[id]; prev != "" && prev != value {
					return nil, errors.New("conflicting legacy recording revisions")
				}
				completed[id] = value
			}
		}
	}
	return completed, nil
}

func (s *StreamlinkTargetStore) SetNativeStatus(status StreamlinkStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.native = &status
}

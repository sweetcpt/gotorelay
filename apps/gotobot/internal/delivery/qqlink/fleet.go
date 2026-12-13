package qqlink

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type targetRuntime struct {
	config  TargetConfig
	runtime *Runtime
}

type GroupBindingRequest struct {
	GroupNumber string
	GroupOpenID string
}

// HistoryRefresher performs a cursor-independent, room-scoped source history
// scan and persists eligible original media into the shared replay cache.
type HistoryRefresher interface {
	Refresh(context.Context, TargetConfig) error
}

// Fleet runs independent group ledgers against one shared LINK history and one
// official QQ Gateway connection.
type Fleet struct {
	app               Config
	stateDir          string
	configPath        string
	history           History
	targetConfigs     []TargetConfig
	targets           []*targetRuntime
	useGateway        bool
	legacyLedger      string
	legacyGroupID     string
	refresher         HistoryRefresher
	permissionCheck   func(context.Context, Config) (bool, error)
	configUpdatedHook func()
	gateway           *Gateway
	targetMu          sync.RWMutex
}

func (f *Fleet) SetHistoryRefresher(refresher HistoryRefresher) {
	if f != nil {
		f.refresher = refresher
	}
}

func (f *Fleet) SetConfigUpdatedHook(hook func()) {
	if f != nil {
		f.configUpdatedHook = hook
	}
}

func (f *Fleet) markConfigUpdated() {
	if f != nil && f.configUpdatedHook != nil {
		f.configUpdatedHook()
	}
}

var safeTargetID = regexp.MustCompile(`^[0-9]{5,20}$`)

// Open reads both the legacy single-group format and the multi-group format.
// A missing or disabled QQ config remains an optional no-op.
func Open(configPath string, history History) (*Fleet, error) {
	b, err := media.ReadBoundedFile(configPath, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("QQ config unreadable")
	}
	var cfg Config
	if json.Unmarshal(b, &cfg) != nil {
		return nil, errors.New("QQ config invalid")
	}
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.AppID == "" || cfg.Secret == "" {
		return nil, errors.New("QQ credentials missing")
	}
	return newFleet(cfg, filepath.Dir(configPath), configPath, history, nil, true)
}

func newFleet(cfg Config, stateDir, configPath string, history History, senderFactory func(Config) Sender, useGateway bool) (*Fleet, error) {
	if history == nil || strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("QQ state directory or replay cache missing")
	}
	targets, legacyOnly, err := configuredTargets(cfg)
	if err != nil {
		return nil, err
	}
	fleet := &Fleet{app: cfg, stateDir: stateDir, configPath: configPath, history: history, useGateway: useGateway, legacyLedger: filepath.Join(stateDir, "ledger.json"), legacyGroupID: cfg.Group}
	for i := range targets {
		target := targets[i]
		if !target.Enabled || strings.TrimSpace(target.Group) == "" {
			continue
		}
		path := filepath.Join(stateDir, "groups", target.ID, "ledger.json")
		if legacyOnly {
			path = fleet.legacyLedger
		} else if target.GroupNumber == cfg.TargetGroupNumber && target.Group == cfg.Group {
			if err := copyLegacyLedger(fleet.legacyLedger, path, target.Group); err != nil {
				return nil, fmt.Errorf("QQ LINK group %s legacy ledger migration failed: %w", target.ID, err)
			}
		}
		groupCfg := Config{Enabled: true, AppID: cfg.AppID, Secret: cfg.Secret, TargetGroupNumber: target.GroupNumber, Group: target.Group, Rooms: target.Rooms, Baselines: target.Baselines, NotBefore: target.NotBefore, SourceNotBefore: target.SourceNotBefore}
		var sender Sender
		if senderFactory != nil {
			sender = senderFactory(groupCfg)
		} else {
			sender = NewClient(groupCfg)
		}
		runtime, err := New(groupCfg, path, history, sender)
		if err != nil {
			log.Printf("QQ LINK group %s disabled: ledger unavailable or invalid", target.ID)
			continue
		}
		fleet.targets = append(fleet.targets, &targetRuntime{config: target, runtime: runtime})
	}
	fleet.targetConfigs = targets
	if len(fleet.targets) == 0 {
		return nil, errors.New("QQ no bound and enabled target groups")
	}
	return fleet, nil
}

// ValidateConfig checks settings without opening ledgers or contacting QQ.
// The dashboard uses it before replacing the startup-only configuration file.
func ValidateConfig(cfg Config) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.Secret) == "" {
		return errors.New("QQ credentials missing")
	}
	_, _, err := configuredTargets(cfg)
	return err
}

func configuredTargets(cfg Config) ([]TargetConfig, bool, error) {
	targets := append([]TargetConfig(nil), cfg.Groups...)
	legacyOnly := len(targets) == 0
	if legacyOnly {
		id := strings.TrimSpace(cfg.TargetGroupNumber)
		if id == "" {
			id = "legacy"
		}
		targets = []TargetConfig{{ID: id, GroupNumber: cfg.TargetGroupNumber, Group: cfg.Group, Enabled: cfg.Enabled, Rooms: cfg.Rooms, Baselines: cfg.Baselines, SourceNotBefore: cfg.SourceNotBefore}}
	}
	if len(targets) == 0 {
		return nil, false, errors.New("QQ no target groups configured")
	}
	seenIDs := make(map[string]struct{}, len(targets))
	seenOpenIDs := make(map[string]struct{}, len(targets))
	hasBoundEnabledTarget := false
	for i := range targets {
		target := targets[i]
		target.ID = strings.TrimSpace(target.ID)
		target.GroupNumber = strings.TrimSpace(target.GroupNumber)
		targets[i] = target
		if target.ID == "" || target.GroupNumber == "" || target.ID != target.GroupNumber || !safeTargetID.MatchString(target.ID) {
			return nil, false, errors.New("QQ target group identifier invalid")
		}
		if _, exists := seenIDs[target.ID]; exists {
			return nil, false, errors.New("duplicate QQ target group")
		}
		seenIDs[target.ID] = struct{}{}
		if !target.Enabled || strings.TrimSpace(target.Group) == "" {
			continue
		}
		if _, exists := seenOpenIDs[target.Group]; exists {
			return nil, false, errors.New("duplicate QQ group binding")
		}
		seenOpenIDs[target.Group] = struct{}{}
		hasBoundEnabledTarget = true
		if len(target.Rooms) == 0 {
			return nil, false, errors.New("QQ target source scope missing")
		}
		for platform, rooms := range target.Rooms {
			if platform != "joylink" && platform != "melink" || len(rooms) == 0 {
				return nil, false, errors.New("unsupported QQ source scope")
			}
			if target.NotBefore.IsZero() {
				for _, room := range rooms {
					if !target.SourceNotBefore[platform+":"+room].IsZero() {
						continue
					}
					id, err := strconv.ParseUint(target.Baselines[platform+":"+room], 10, 64)
					if err != nil || id == 0 {
						return nil, false, errors.New("QQ first-enable source head baseline missing")
					}
				}
			}
		}
	}
	if !hasBoundEnabledTarget {
		return nil, false, errors.New("QQ no bound and enabled target groups")
	}
	return targets, legacyOnly, nil
}

func copyLegacyLedger(source, destination, group string) error {
	if _, err := os.Stat(destination); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, err := media.ReadBoundedFile(source, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var old ledger
	if json.Unmarshal(b, &old) != nil || old.Version != 1 || old.Group != group || old.Entries == nil || old.Started.IsZero() {
		return errors.New("legacy ledger does not match the existing group")
	}
	return DurableWrite(destination, b)
}

// Initialize persists each target independently. A damaged group ledger does
// not prevent other already-opened groups from continuing.
func (f *Fleet) Initialize() error {
	var failures []error
	initialized := 0
	for _, target := range f.targets {
		if err := target.runtime.Initialize(); err != nil {
			failures = append(failures, fmt.Errorf("group %s initialization: %w", target.config.ID, err))
			continue
		}
		initialized++
	}
	if initialized == 0 {
		return errors.Join(failures...)
	}
	for _, err := range failures {
		log.Printf("QQ LINK target initialization skipped: %v", err)
	}
	return nil
}

// Tick processes every target even when another target has a failed or
// uncertain operation. Each Runtime blocks only its own group.
func (f *Fleet) Tick(ctx context.Context) error {
	var failures []error
	f.targetMu.RLock()
	targets := append([]*targetRuntime(nil), f.targets...)
	f.targetMu.RUnlock()
	for _, target := range targets {
		if err := target.runtime.Tick(ctx); err != nil {
			failures = append(failures, fmt.Errorf("group %s: %w", target.config.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (f *Fleet) Run(ctx context.Context) {
	var online atomic.Bool
	bindRequests := make(chan GroupBindingRequest, 8)
	if f.useGateway {
		gatewayClient := NewClient(Config{AppID: f.app.AppID, Secret: f.app.Secret})
		groupNumbers := make(map[string]string, len(f.targets))
		for _, target := range f.targets {
			groupNumbers[target.config.Group] = target.config.GroupNumber
		}
		pendingGroupNumbers := make(map[string]struct{})
		for _, target := range f.targetConfigs {
			if target.Group == "" && !target.Enabled {
				pendingGroupNumbers[target.GroupNumber] = struct{}{}
			}
		}
		gateway := &Gateway{client: gatewayClient, path: filepath.Join(f.stateDir, "gateway-status.json"), ready: &online, groupNumbers: groupNumbers, pendingGroupNumbers: pendingGroupNumbers, bindRequests: bindRequests}
		f.gateway = gateway
		go gateway.Run(ctx)
	} else {
		online.Store(true)
	}
	if f.useGateway {
		go f.runBindingWorker(ctx, bindRequests)
	}
	for ctx.Err() == nil {
		delay := 30 * time.Second
		if !online.Load() {
			if !wait(ctx, 2*time.Second) {
				return
			}
			continue
		}
		if err := f.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("QQ LINK delivery cycle: %v", err)
			delay = 5 * time.Minute
			var rejected *RejectedError
			if errors.As(err, &rejected) && rejected.RetryAfter > delay {
				delay = rejected.RetryAfter
			}
		}
		if !wait(ctx, delay) {
			return
		}
	}
}

func (f *Fleet) runBindingWorker(ctx context.Context, requests <-chan GroupBindingRequest) {
	// A group can become authorized while the process is down or after an
	// earlier bind attempt. Recheck once immediately instead of waiting for the
	// first periodic tick after startup.
	f.refreshBoundTargets(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			if err := f.bindGroup(ctx, request); err != nil {
				log.Printf("QQ LINK group binding request rejected: %v", err)
			} else if f.gateway != nil {
				f.gateway.addGroupBinding(request.GroupOpenID, request.GroupNumber)
			}
		case <-t.C:
			f.refreshBoundTargets(ctx)
		}
	}
}

func (f *Fleet) bindGroup(ctx context.Context, request GroupBindingRequest) error {
	index := f.targetIndex(request.GroupNumber)
	if index < 0 || request.GroupOpenID == "" {
		return errors.New("unknown QQ target group")
	}
	target := f.targetConfigs[index]
	if target.Group != "" && target.Group == request.GroupOpenID {
		return nil
	}
	if target.Group != "" && target.Group != request.GroupOpenID {
		return errors.New("QQ target group is already bound elsewhere")
	}
	if target.Group == "" {
		target.Group = request.GroupOpenID
		target.BoundAt = time.Now().UTC()
		target.BindingMethod = "explicit_group_at_command"
	}
	clientConfig := Config{AppID: f.app.AppID, Secret: f.app.Secret, TargetGroupNumber: target.GroupNumber, Group: target.Group}
	client := NewClient(clientConfig)
	allowed, permissionErr := f.groupProactiveAllowed(ctx, clientConfig)
	if allowed {
		if err := f.refreshHistory(ctx, &target); err != nil {
			return fmt.Errorf("QQ target history refresh failed: %w", err)
		}
		target.Enabled = true
	} else {
		target.Enabled = false
	}
	var next *Runtime
	if allowed {
		var err error
		next, err = f.newTargetRuntime(target, client)
		if err != nil {
			return err
		}
		if err = next.Initialize(); err != nil {
			return errors.New("QQ target ledger initialization failed")
		}
	}
	if err := f.persistTarget(index, target); err != nil {
		return err
	}
	f.targetConfigs[index] = target
	f.markConfigUpdated()
	if next != nil {
		f.targetMu.Lock()
		f.targets = append(f.targets, &targetRuntime{config: target, runtime: next})
		f.targetMu.Unlock()
		log.Printf("QQ LINK group %s bound and enabled", target.ID)
		return nil
	}
	if permissionErr != nil {
		log.Printf("QQ LINK group %s bound; proactive permission lookup pending", target.ID)
	} else {
		log.Printf("QQ LINK group %s bound; proactive permission is disabled", target.ID)
	}
	return nil
}

func (f *Fleet) refreshBoundTargets(ctx context.Context) {
	for index, target := range f.targetConfigs {
		if target.Group == "" || target.Enabled || target.BindingMethod != "explicit_group_at_command" {
			continue
		}
		client := NewClient(Config{AppID: f.app.AppID, Secret: f.app.Secret, TargetGroupNumber: target.GroupNumber, Group: target.Group})
		allowed, err := f.groupProactiveAllowed(ctx, Config{AppID: f.app.AppID, Secret: f.app.Secret, TargetGroupNumber: target.GroupNumber, Group: target.Group})
		if err != nil {
			log.Printf("QQ LINK group %s proactive permission lookup deferred", target.ID)
			continue
		}
		if !allowed {
			continue
		}
		log.Printf("QQ LINK group %s proactive permission enabled; source history scan starting", target.ID)
		if err := f.refreshHistory(ctx, &target); err != nil {
			log.Printf("QQ LINK group %s source history refresh deferred: %v", target.ID, err)
			continue
		}
		next, err := f.newTargetRuntime(target, client)
		if err != nil || next.Initialize() != nil {
			log.Printf("QQ LINK group %s enable deferred: target ledger unavailable", target.ID)
			continue
		}
		target.Enabled = true
		if err := f.persistTarget(index, target); err != nil {
			log.Printf("QQ LINK group %s enable deferred: config persistence failed", target.ID)
			continue
		}
		f.targetConfigs[index] = target
		f.markConfigUpdated()
		f.targetMu.Lock()
		f.targets = append(f.targets, &targetRuntime{config: target, runtime: next})
		f.targetMu.Unlock()
		log.Printf("QQ LINK group %s proactive permission enabled; queued delivery started", target.ID)
	}
}

func (f *Fleet) groupProactiveAllowed(ctx context.Context, cfg Config) (bool, error) {
	if f.permissionCheck != nil {
		return f.permissionCheck(ctx, cfg)
	}
	return NewClient(cfg).GroupProactiveAllowed(ctx)
}

func (f *Fleet) refreshHistory(ctx context.Context, target *TargetConfig) error {
	if target == nil || target.HistoryBackfilledAt != nil || target.NotBefore.IsZero() {
		return nil
	}
	if f.refresher == nil {
		return errors.New("source history refresher unavailable")
	}
	if err := f.refresher.Refresh(ctx, *target); err != nil {
		return err
	}
	now := time.Now().UTC()
	target.HistoryBackfilledAt = &now
	return nil
}

func (f *Fleet) targetIndex(groupNumber string) int {
	for i, target := range f.targetConfigs {
		if target.GroupNumber == groupNumber {
			return i
		}
	}
	return -1
}

func (f *Fleet) newTargetRuntime(target TargetConfig, sender Sender) (*Runtime, error) {
	path := filepath.Join(f.stateDir, "groups", target.ID, "ledger.json")
	groupConfig := Config{Enabled: true, AppID: f.app.AppID, Secret: f.app.Secret, TargetGroupNumber: target.GroupNumber, Group: target.Group, Rooms: target.Rooms, Baselines: target.Baselines, NotBefore: target.NotBefore, SourceNotBefore: target.SourceNotBefore}
	if sender == nil {
		sender = NewClient(groupConfig)
	}
	if target.Group == f.legacyGroupID && target.GroupNumber == f.app.TargetGroupNumber {
		if err := copyLegacyLedger(f.legacyLedger, path, target.Group); err != nil {
			return nil, errors.New("QQ target ledger migration failed")
		}
	}
	return New(groupConfig, path, f.history, sender)
}

func (f *Fleet) persistTarget(index int, target TargetConfig) error {
	if f.configPath == "" {
		return nil
	}
	ConfigWriteMu.Lock()
	defer ConfigWriteMu.Unlock()
	b, err := media.ReadBoundedFile(f.configPath, media.MaxMetadataFileBytes)
	if err != nil {
		return errors.New("QQ config unavailable for group binding")
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil {
		return errors.New("QQ config invalid for group binding")
	}
	var rows []map[string]json.RawMessage
	if json.Unmarshal(root["groups"], &rows) != nil || index < 0 || index >= len(rows) {
		return errors.New("QQ target group config missing")
	}
	encoded, _ := json.Marshal(target.Group)
	rows[index]["group_openid"] = encoded
	encoded, _ = json.Marshal(target.Enabled)
	rows[index]["enabled"] = encoded
	if !target.BoundAt.IsZero() {
		encoded, _ = json.Marshal(target.BoundAt)
		rows[index]["bound_at"] = encoded
	}
	if target.BindingMethod != "" {
		encoded, _ = json.Marshal(target.BindingMethod)
		rows[index]["binding_method"] = encoded
	}
	if target.HistoryBackfilledAt != nil {
		encoded, _ = json.Marshal(target.HistoryBackfilledAt)
		rows[index]["history_backfilled_at"] = encoded
	}
	encoded, err = json.Marshal(rows)
	if err != nil {
		return err
	}
	root["groups"] = encoded
	updated, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return DurableWrite(f.configPath, updated)
}

func wait(ctx context.Context, delay time.Duration) bool {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

package ops

import (
	"gotobot/internal/media"

	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/store/state"
	"gotobot/internal/scheduler/tasks"
)

// RouteAuthority controls the migration order between the legacy ops route
// files and AccountStore. The default preserves existing installations while
// allowing AccountStore to become the single source of truth incrementally.
type RouteAuthority string

const (
	RouteLegacyFirst  RouteAuthority = "legacy_first"
	RouteAccountFirst RouteAuthority = "account_store_first"
	RouteAccountOnly  RouteAuthority = "account_store_only"
)

func ParseRouteAuthority(value string) (RouteAuthority, error) {
	switch RouteAuthority(strings.ToLower(strings.TrimSpace(value))) {
	case "", RouteLegacyFirst:
		return RouteLegacyFirst, nil
	case RouteAccountFirst:
		return RouteAccountFirst, nil
	case RouteAccountOnly:
		return RouteAccountOnly, nil
	default:
		return "", fmt.Errorf("route authority must be legacy_first, account_store_first, or account_store_only")
	}
}

// Target is an administrator-managed Telegram delivery destination. It holds
// only the fields needed to resolve a peer; credentials stay in the existing
// MTProto session and are never persisted here.
type Target struct {
	ID          string         `json:"id"`
	DisplayName string         `json:"display_name"`
	Kind        tasks.PeerKind `json:"kind"`
	TelegramID  int64          `json:"telegram_id,omitempty"`
	Username    string         `json:"username,omitempty"`
	Enabled     bool           `json:"enabled"`
}

func (t Target) taskTarget() tasks.Target {
	return tasks.Target{
		Kind:     t.Kind,
		ID:       t.TelegramID,
		Username: t.Username,
		Title:    t.DisplayName,
	}
}

// RouteDestination points at one managed Target. Required destinations must
// succeed for a task to complete; optional failures are warnings.
type RouteDestination struct {
	TargetID string `json:"target_id"`
	Required bool   `json:"required"`
}

// RouteRule is evaluated by ascending priority. The first enabled rule with
// at least one enabled destination wins.
type RouteRule struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Priority     int                `json:"priority"`
	Enabled      bool               `json:"enabled"`
	Match        tasks.RouteSource  `json:"match"`
	Destinations []RouteDestination `json:"destinations"`
}

// AuditEntry is intentionally narrow: it records administrative intent
// without copying task media paths, credentials, or raw request payloads.
type AuditEntry struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"`
	Subject string    `json:"subject"`
	Detail  string    `json:"detail,omitempty"`
}

// Preview reports which rule would be used for a future task. Fallback means
// the caller's legacy Task.Target remains the delivery target.
type Preview struct {
	Source     tasks.RouteSource `json:"source"`
	Matched    bool              `json:"matched"`
	RuleID     string            `json:"rule_id,omitempty"`
	RuleName   string            `json:"rule_name,omitempty"`
	Deliveries []tasks.Delivery  `json:"deliveries,omitempty"`
	Fallback   bool              `json:"fallback"`
}

// Manager keeps the independent administrator state files coherent in memory
// and writes each file through the shared atomic-write helper.
// RoomRuleSource exposes the panel's per-room delivery rules to the planner.
// The accounts UI writes these; before this hook nothing ever read them, so a
// rule configured in the panel had no effect on delivery.
type RoomRuleSource interface {
	RoomRule(roomKey string) (RoomDeliveryRule, bool)
	TelegramTargets() []TelegramTarget
}

type platformGate interface {
	PlatformEnabled(platform AccountPlatform) bool
}

type sourceDeliveryRuleSource interface {
	DeliveryRule(platform AccountPlatform, sourceAccountID string) (RoomDeliveryRule, bool)
}

type sourceRouteSnapshotSource interface {
	DeliveryRouteSnapshot(platform AccountPlatform, sourceAccountID string) (tasks.RouteSnapshot, bool)
}

func RouteSourcePlatform(source tasks.RouteSource) AccountPlatform {
	site := strings.ToLower(strings.TrimSpace(source.Site))
	switch {
	case strings.Contains(site, "showroom"):
		return PlatformShowroom
	case site == "x" || strings.Contains(site, "twitter") || strings.Contains(site, "x.com"):
		return PlatformX
	case strings.Contains(site, "instagram"):
		return PlatformInstagram
	case strings.Contains(site, "youtube") || strings.Contains(site, "youtu.be"):
		return PlatformYouTube
	case site == "streamlink" || strings.Contains(site, "streamlink"):
		return PlatformStreamlink
	case strings.Contains(site, "melink") || strings.Contains(site, "equal-love"):
		return PlatformMELink
	case strings.Contains(site, "joylink"):
		return PlatformJOYLink
	case strings.Contains(site, "tiktoklive") || strings.Contains(site, "tiktok-live"):
		return PlatformTikTokLive
	case strings.Contains(site, "tiktok"):
		return PlatformTikTok
	default:
		return ""
	}
}

type Manager struct {
	targetsPath string
	routesPath  string
	auditPath   string

	mu      sync.RWMutex
	targets map[string]Target
	routes  map[string]RouteRule
	audit   []AuditEntry

	// roomRules provides AccountStore routes. authority controls migration order.
	roomRules      RoomRuleSource
	routeAuthority RouteAuthority
	uploadPriority []tasks.Platform
}

// SetRoomRules installs the panel room-rule source. Called during startup.
func (m *Manager) SetRoomRules(source RoomRuleSource) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.roomRules = source
}

func (m *Manager) SetUploadPriority(platforms []tasks.Platform) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uploadPriority = append([]tasks.Platform(nil), platforms...)
}

// SetRouteAuthority selects the route migration mode. It never mutates route
// files or AccountStore data; switching back is therefore immediate.
func (m *Manager) SetRouteAuthority(value string) error {
	authority, err := ParseRouteAuthority(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routeAuthority = authority
	return nil
}

// RouteAuthority reports the currently effective routing authority without
// exposing or mutating persisted route/account state.
func (m *Manager) RouteAuthority() RouteAuthority {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.routeAuthority == "" {
		return RouteLegacyFirst
	}
	return m.routeAuthority
}

// roomRuleDeliveries builds deliveries from the source-specific route snapshot.
// Non-Telegram destinations remain available even when Telegram is disabled.
func (m *Manager) roomRuleDeliveries(source tasks.RouteSource) []tasks.Delivery {
	if m.roomRules == nil || source.Account == "" {
		return nil
	}
	sourcePlatform := RouteSourcePlatform(source)
	if !validPlatform(sourcePlatform) {
		return nil
	}
	if gate, ok := m.roomRules.(platformGate); ok && !gate.PlatformEnabled(sourcePlatform) {
		return nil
	}
	snapshotSource, ok := m.roomRules.(sourceRouteSnapshotSource)
	if !ok {
		var rule RoomDeliveryRule
		var found bool
		if generic, ok := m.roomRules.(sourceDeliveryRuleSource); ok {
			rule, found = generic.DeliveryRule(sourcePlatform, source.Account)
		} else {
			rule, found = m.roomRules.RoomRule(source.Account)
		}
		if !found || !rule.TelegramEnabled || len(rule.TelegramTargetIDs) == 0 {
			return nil
		}
		targets := make(map[string]TelegramTarget)
		for _, target := range m.roomRules.TelegramTargets() {
			targets[target.ID] = target
		}
		deliveries := make([]tasks.Delivery, 0, len(rule.TelegramTargetIDs))
		for _, id := range rule.TelegramTargetIDs {
			target, exists := targets[id]
			if !exists || !target.Enabled || target.Verification != TargetVerified || target.ChatID == 0 {
				continue
			}
			deliveries = append(deliveries, tasks.Delivery{
				TargetID: "room:" + rule.RoomKey + ":" + target.ID, DisplayName: target.DisplayName,
				Target:   TelegramChannelTarget(target),
				Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending,
			})
		}
		return deliveries
	}
	var route tasks.RouteSnapshot
	var found bool
	if accounts, ok := snapshotSource.(*AccountStore); ok && len(m.uploadPriority) != 0 {
		route, found = accounts.deliveryRouteSnapshotWithPriority(sourcePlatform, source.Account, m.uploadPriority)
	} else {
		route, found = snapshotSource.DeliveryRouteSnapshot(sourcePlatform, source.Account)
	}
	if !found || len(route.Deliveries) == 0 {
		return nil
	}
	targets := make(map[string]TelegramTarget)
	for _, target := range m.roomRules.TelegramTargets() {
		targets[target.ID] = target
	}
	deliveries := make([]tasks.Delivery, 0, len(route.Deliveries))
	for _, spec := range route.Deliveries {
		if !spec.Configured {
			continue
		}
		delivery := tasks.Delivery{
			TargetID:          spec.ID,
			DisplayName:       string(spec.Platform) + ":" + spec.AccountID,
			Platform:          spec.Platform,
			AccountID:         spec.AccountID,
			Required:          spec.Required,
			Status:            tasks.DeliveryPending,
			DependsOn:         append([]string(nil), spec.DependsOn...),
			TitleTemplate:     route.TitleTemplate,
			Description:       route.Description,
			Tags:              append([]string(nil), route.Tags...),
			Partition:         route.Partition,
			Copyright:         route.Copyright,
			BilibiliDTime:     route.BilibiliDTime,
			BilibiliLine:      route.BilibiliLine,
			BilibiliSubmit:    route.BilibiliSubmit,
			BilibiliDynamic:   route.BilibiliDynamic,
			BilibiliNoReprint: route.BilibiliNoReprint,
			SourceURL:         route.SourceURL,
			SourceDisplayName: route.SourceDisplayName,
			RemoteDir:         strings.TrimSpace(spec.RemoteDir),
			SeasonID:          strings.TrimSpace(spec.SeasonID),
		}
		if spec.Platform == tasks.PlatformTelegram {
			target, exists := targets[spec.AccountID]
			if !exists || !target.Enabled || target.Verification != TargetVerified || target.ChatID == 0 {
				continue
			}
			delivery.DisplayName = target.DisplayName
			delivery.Target = TelegramChannelTarget(target)
		}
		if spec.Platform == tasks.PlatformOpenList {
			if store, ok := m.roomRules.(*AccountStore); ok {
				for _, ol := range store.OpenListTargets() {
					if ol.ID == spec.AccountID && strings.TrimSpace(ol.DisplayName) != "" {
						delivery.DisplayName = ol.DisplayName
						break
					}
				}
			}
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries
}

// normalizeChatID converts a Bot API channel id (-100xxxxxxxxxx) to the bare
// MTProto channel id the uploader expects.
func normalizeChatID(chatID int64) int64 {
	if chatID < -1000000000000 {
		return -chatID - 1000000000000
	}
	return chatID
}

// TelegramChannelTarget is the sole conversion boundary from a stored target
// (which accepts Bot API -100… channel IDs) to the bare MTProto channel ID.
// Replay verification and delivery must use this exact conversion too.
func TelegramChannelTarget(target TelegramTarget) tasks.Target {
	return tasks.Target{Kind: tasks.PeerChannel, ID: normalizeChatID(target.ChatID), Title: target.DisplayName}
}

func NewManager(targetsPath, routesPath, auditPath string) (*Manager, error) {
	manager := &Manager{
		targetsPath:    strings.TrimSpace(targetsPath),
		routesPath:     strings.TrimSpace(routesPath),
		auditPath:      strings.TrimSpace(auditPath),
		targets:        make(map[string]Target),
		routes:         make(map[string]RouteRule),
		routeAuthority: RouteLegacyFirst,
	}
	if err := manager.load(); err != nil {
		return nil, err
	}
	return manager, nil
}

func (m *Manager) Targets() []Target {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Target, 0, len(m.targets))
	for _, target := range m.targets {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayName == out[j].DisplayName {
			return out[i].ID < out[j].ID
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out
}

func (m *Manager) Routes() []RouteRule {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return sortedRoutes(m.routes)
}

func (m *Manager) Audit() []AuditEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]AuditEntry(nil), m.audit...)
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out
}

func (m *Manager) CreateTarget(target Target) (Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	target, err := normalizeTarget(target)
	if err != nil {
		return Target{}, err
	}
	if _, exists := m.targets[target.ID]; exists {
		return Target{}, fmt.Errorf("target %q already exists", target.ID)
	}
	m.targets[target.ID] = target
	if err := m.saveTargetsLocked(); err != nil {
		delete(m.targets, target.ID)
		return Target{}, err
	}
	if err := m.addAuditLocked("target.create", target.ID, target.DisplayName); err != nil {
		return Target{}, err
	}
	return target, nil
}

func (m *Manager) UpdateTarget(id string, target Target) (Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id = strings.TrimSpace(id)
	if _, exists := m.targets[id]; !exists {
		return Target{}, fmt.Errorf("target %q not found", id)
	}
	target.ID = id
	target, err := normalizeTarget(target)
	if err != nil {
		return Target{}, err
	}
	previous := m.targets[id]
	m.targets[id] = target
	if err := m.saveTargetsLocked(); err != nil {
		m.targets[id] = previous
		return Target{}, err
	}
	if err := m.addAuditLocked("target.update", id, target.DisplayName); err != nil {
		return Target{}, err
	}
	return target, nil
}

func (m *Manager) DeleteTarget(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id = strings.TrimSpace(id)
	target, exists := m.targets[id]
	if !exists {
		return fmt.Errorf("target %q not found", id)
	}
	for _, rule := range m.routes {
		for _, destination := range rule.Destinations {
			if destination.TargetID == id {
				return fmt.Errorf("target %q is used by route %q", id, rule.ID)
			}
		}
	}
	delete(m.targets, id)
	if err := m.saveTargetsLocked(); err != nil {
		m.targets[id] = target
		return err
	}
	return m.addAuditLocked("target.delete", id, target.DisplayName)
}

func (m *Manager) CreateRoute(rule RouteRule) (RouteRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createRouteLocked(rule)
}

func (m *Manager) createRouteLocked(rule RouteRule) (RouteRule, error) {
	rule, err := normalizeRule(rule, m.targets, m.routes, "")
	if err != nil {
		return RouteRule{}, err
	}
	if _, exists := m.routes[rule.ID]; exists {
		return RouteRule{}, fmt.Errorf("route %q already exists", rule.ID)
	}
	m.routes[rule.ID] = rule
	if err := m.saveRoutesLocked(); err != nil {
		delete(m.routes, rule.ID)
		return RouteRule{}, err
	}
	if err := m.addAuditLocked("route.create", rule.ID, rule.Name); err != nil {
		return RouteRule{}, err
	}
	return cloneRule(rule), nil
}

func (m *Manager) UpdateRoute(id string, rule RouteRule) (RouteRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateRouteLocked(id, rule)
}

func (m *Manager) updateRouteLocked(id string, rule RouteRule) (RouteRule, error) {
	id = strings.TrimSpace(id)
	previous, exists := m.routes[id]
	if !exists {
		return RouteRule{}, fmt.Errorf("route %q not found", id)
	}
	rule.ID = id
	rule, err := normalizeRule(rule, m.targets, m.routes, id)
	if err != nil {
		return RouteRule{}, err
	}
	m.routes[id] = rule
	if err := m.saveRoutesLocked(); err != nil {
		m.routes[id] = previous
		return RouteRule{}, err
	}
	if err := m.addAuditLocked("route.update", id, rule.Name); err != nil {
		return RouteRule{}, err
	}
	return cloneRule(rule), nil
}

func (m *Manager) DeleteRoute(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id = strings.TrimSpace(id)
	rule, exists := m.routes[id]
	if !exists {
		return fmt.Errorf("route %q not found", id)
	}
	delete(m.routes, id)
	if err := m.saveRoutesLocked(); err != nil {
		m.routes[id] = rule
		return err
	}
	return m.addAuditLocked("route.delete", id, rule.Name)
}

// Plan freezes delivery targets for one task. No matching or effective rule
// deliberately falls back to the original Task.Target to retain old behavior.
func (m *Manager) Plan(task tasks.Task) (tasks.Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	source := task.RoutingSource()
	deliveries, _, _ := m.resolveByAuthorityLocked(source)
	if len(deliveries) == 0 {
		// An unconfigured source keeps the producer-provided target in every
		// migration mode. account_store_only disables legacy route files, not
		// the safety fallback required by Telegram and API callers.
		return task.FreezeDeliveries(), nil
	}
	task.Deliveries = cloneDeliveries(deliveries)
	return task.FreezeDeliveries(), nil
}

func (m *Manager) Preview(source tasks.RouteSource) (Preview, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	source = source.Normalized()
	deliveries, rule, matched := m.resolveByAuthorityLocked(source)
	preview := Preview{
		Source:     source,
		Matched:    matched,
		Deliveries: cloneDeliveries(deliveries),
		Fallback:   len(deliveries) == 0,
	}
	if rule != nil {
		preview.RuleID = rule.ID
		preview.RuleName = rule.Name
	} else if len(deliveries) > 0 {
		preview.RuleID = "account-store"
		preview.RuleName = "AccountStore"
	}
	return preview, nil
}

func (m *Manager) resolveByAuthorityLocked(source tasks.RouteSource) ([]tasks.Delivery, *RouteRule, bool) {
	authority := m.routeAuthority
	if authority == "" {
		authority = RouteLegacyFirst
	}
	switch authority {
	case RouteAccountOnly:
		deliveries := m.roomRuleDeliveries(source)
		return deliveries, nil, len(deliveries) > 0
	case RouteAccountFirst:
		if deliveries := m.roomRuleDeliveries(source); len(deliveries) > 0 {
			return deliveries, nil, true
		}
		return m.resolveLocked(source)
	default:
		if deliveries, rule, matched := m.resolveLocked(source); len(deliveries) > 0 {
			return deliveries, rule, matched
		}
		deliveries := m.roomRuleDeliveries(source)
		return deliveries, nil, len(deliveries) > 0
	}
}

func (m *Manager) AddAudit(action, subject, detail string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addAuditLocked(action, subject, detail)
}

func (m *Manager) resolveLocked(source tasks.RouteSource) ([]tasks.Delivery, *RouteRule, bool) {
	for _, rule := range sortedRoutes(m.routes) {
		if !rule.Enabled || !matches(rule.Match, source) {
			continue
		}
		deliveries := make([]tasks.Delivery, 0, len(rule.Destinations))
		for _, destination := range rule.Destinations {
			target, found := m.targets[destination.TargetID]
			if !found || !target.Enabled {
				continue
			}
			deliveries = append(deliveries, tasks.Delivery{
				TargetID:    target.ID,
				DisplayName: target.DisplayName,
				Target:      target.taskTarget(),
				Required:    destination.Required,
				Status:      tasks.DeliveryPending,
			})
		}
		if len(deliveries) > 0 {
			ruleCopy := cloneRule(rule)
			return deliveries, &ruleCopy, true
		}
	}
	return nil, nil, false
}

func (m *Manager) load() error {
	var targets []Target
	if err := loadJSON(m.targetsPath, &targets); err != nil {
		return fmt.Errorf("load ops targets: %w", err)
	}
	for _, target := range targets {
		normalized, err := normalizeTarget(target)
		if err != nil {
			return fmt.Errorf("invalid persisted target: %w", err)
		}
		if _, exists := m.targets[normalized.ID]; exists {
			return fmt.Errorf("duplicate persisted target %q", normalized.ID)
		}
		m.targets[normalized.ID] = normalized
	}

	var routes []RouteRule
	if err := loadJSON(m.routesPath, &routes); err != nil {
		return fmt.Errorf("load ops routes: %w", err)
	}
	for _, rule := range routes {
		normalized, err := normalizeRule(rule, m.targets, m.routes, "")
		if err != nil {
			return fmt.Errorf("invalid persisted route: %w", err)
		}
		if _, exists := m.routes[normalized.ID]; exists {
			return fmt.Errorf("duplicate persisted route %q", normalized.ID)
		}
		m.routes[normalized.ID] = normalized
	}
	if err := loadJSON(m.auditPath, &m.audit); err != nil {
		return fmt.Errorf("load ops audit: %w", err)
	}
	return nil
}

func (m *Manager) saveTargetsLocked() error {
	return saveJSON(m.targetsPath, m.targetsSliceLocked())
}

func (m *Manager) saveRoutesLocked() error {
	return saveJSON(m.routesPath, sortedRoutes(m.routes))
}

func (m *Manager) addAuditLocked(action, subject, detail string) error {
	action = strings.TrimSpace(action)
	subject = strings.TrimSpace(subject)
	if action == "" || subject == "" {
		return errors.New("audit action and subject are required")
	}
	m.audit = append(m.audit, AuditEntry{
		At:      time.Now().UTC(),
		Action:  action,
		Subject: subject,
		Detail:  safeAuditDetail(detail),
	})
	if err := saveJSON(m.auditPath, m.audit); err != nil {
		m.audit = m.audit[:len(m.audit)-1]
		return err
	}
	return nil
}

func (m *Manager) targetsSliceLocked() []Target {
	out := make([]Target, 0, len(m.targets))
	for _, target := range m.targets {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func normalizeTarget(target Target) (Target, error) {
	target.ID = strings.TrimSpace(target.ID)
	target.DisplayName = strings.TrimSpace(target.DisplayName)
	target.Username = strings.TrimPrefix(strings.TrimSpace(target.Username), "@")
	if !validIdentifier(target.ID) {
		return Target{}, errors.New("target id must contain 1-80 letters, digits, dot, dash, or underscore")
	}
	if target.DisplayName == "" || len([]rune(target.DisplayName)) > 120 {
		return Target{}, errors.New("target display name must contain 1-120 characters")
	}
	switch target.Kind {
	case tasks.PeerUser, tasks.PeerChat, tasks.PeerChannel:
	default:
		return Target{}, errors.New("target kind must be user, chat, or channel")
	}
	if target.TelegramID == 0 && target.Username == "" {
		return Target{}, errors.New("target requires telegram_id or username")
	}
	if strings.ContainsAny(target.Username, " \t\r\n") || len([]rune(target.Username)) > 128 {
		return Target{}, errors.New("target username is invalid")
	}
	return target, nil
}

func normalizeRule(rule RouteRule, targets map[string]Target, existing map[string]RouteRule, updatingID string) (RouteRule, error) {
	rule.ID = strings.TrimSpace(rule.ID)
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Match = rule.Match.Normalized()
	if !validIdentifier(rule.ID) {
		return RouteRule{}, errors.New("route id must contain 1-80 letters, digits, dot, dash, or underscore")
	}
	if rule.Name == "" || len([]rune(rule.Name)) > 120 {
		return RouteRule{}, errors.New("route name must contain 1-120 characters")
	}
	if rule.Priority < 0 {
		return RouteRule{}, errors.New("route priority must be zero or greater")
	}
	if len(rule.Destinations) == 0 {
		return RouteRule{}, errors.New("route requires at least one destination")
	}
	for id, other := range existing {
		if id != updatingID && other.Priority == rule.Priority {
			return RouteRule{}, fmt.Errorf("route priority %d is already used by %q", rule.Priority, id)
		}
	}
	seen := make(map[string]struct{}, len(rule.Destinations))
	for index := range rule.Destinations {
		destination := &rule.Destinations[index]
		destination.TargetID = strings.TrimSpace(destination.TargetID)
		if _, found := targets[destination.TargetID]; !found {
			return RouteRule{}, fmt.Errorf("route target %q does not exist", destination.TargetID)
		}
		if _, duplicated := seen[destination.TargetID]; duplicated {
			return RouteRule{}, fmt.Errorf("route target %q is duplicated", destination.TargetID)
		}
		seen[destination.TargetID] = struct{}{}
	}
	return cloneRule(rule), nil
}

func matches(match, source tasks.RouteSource) bool {
	match = match.Normalized()
	source = source.Normalized()
	return (match.Site == "" || match.Site == source.Site) &&
		(match.Account == "" || match.Account == source.Account) &&
		(match.ContentID == "" || match.ContentID == source.ContentID)
}

func sortedRoutes(routes map[string]RouteRule) []RouteRule {
	out := make([]RouteRule, 0, len(routes))
	for _, rule := range routes {
		out = append(out, cloneRule(rule))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority == out[j].Priority {
			return out[i].ID < out[j].ID
		}
		return out[i].Priority < out[j].Priority
	})
	return out
}

func cloneRule(rule RouteRule) RouteRule {
	rule.Destinations = append([]RouteDestination(nil), rule.Destinations...)
	return rule
}

func cloneDeliveries(deliveries []tasks.Delivery) []tasks.Delivery {
	return append([]tasks.Delivery(nil), deliveries...)
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > 80 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func safeAuditDetail(detail string) string {
	detail = strings.TrimSpace(detail)
	if len([]rune(detail)) > 160 {
		detail = string([]rune(detail)[:160])
	}
	return detail
}

func loadJSON(path string, target any) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, target)
}

func saveJSON(path string, value any) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return state.AtomicWriteFile(filepath.Clean(path), data, 0o600)
}

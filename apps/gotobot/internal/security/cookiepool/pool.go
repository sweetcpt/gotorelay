package cookiepool

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	stateVersion = 1

	StatusReady    = "ready"
	StatusCooling  = "cooling"
	StatusDisabled = "disabled"

	OutcomeSuccess       = "success"
	OutcomeRateLimited   = "rate_limited"
	OutcomeAuthRequired  = "auth_required"
	OutcomeRiskStop      = "risk_stop"
	OutcomeSourceChanged = "source_changed"
	OutcomeFailed        = "failed"
)

var MissAVDomains = []string{"missav.ws", "missav.ai", "missav.com", "missav.live"}

var rateLimitCooldowns = []time.Duration{
	5 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
	60 * time.Minute,
}

// Scope describes one concrete consumer of a cookie.
type Scope struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Group   string   `json:"group,omitempty"`
	Domains []string `json:"-"`
}

// File is an internal, redacted cookie-file descriptor. Path never leaves the
// process and is not serialized into the registry or returned by the API.
type File struct {
	ID            string
	TargetID      string
	SlotID        string
	Path          string
	Platform      string
	Label         string
	Domains       []string
	Present       bool
	UsingFallback bool
}

// Lease is the cookie snapshot used by one logical request.
type Lease struct {
	ScopeID  string
	CookieID string
	Path     string
}

// UsageState is safe to expose as API metadata. It contains no path or
// credential value.
type UsageState struct {
	Status        string    `json:"status"`
	CooldownUntil time.Time `json:"cooldown_until,omitempty"`
	FailureStreak int       `json:"failure_streak,omitempty"`
	AlertLevel    int       `json:"alert_level,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type UsageMetadata struct {
	SelectedScopes   []string              `json:"usage_scopes,omitempty"`
	CompatibleScopes []string              `json:"compatible_scopes,omitempty"`
	ScopeStates      map[string]UsageState `json:"usage_states,omitempty"`
}

type FileResolver func() ([]File, error)
type AlertFunc func(context.Context, string, string) error

type persistedState struct {
	Version     int                       `json:"version"`
	Migrated    bool                      `json:"migrated"`
	Assignments map[string][]string       `json:"assignments"`
	Scopes      map[string]persistedScope `json:"scopes"`
}

type persistedScope struct {
	Cursor     int                   `json:"cursor"`
	Configured bool                  `json:"configured"`
	Cookies    map[string]UsageState `json:"cookies"`
}

// Pool owns the durable binding registry and the per-scope round-robin state.
type Pool struct {
	mu      sync.Mutex
	path    string
	scopes  map[string]Scope
	state   persistedState
	resolve FileResolver
	alert   AlertFunc
	now     func() time.Time
}

func New(path string, scopes []Scope, resolve FileResolver) (*Pool, error) {
	if resolve == nil {
		return nil, errors.New("cookie file resolver is required")
	}
	p := &Pool{
		path:    strings.TrimSpace(path),
		scopes:  make(map[string]Scope, len(scopes)),
		resolve: resolve,
		now:     func() time.Time { return time.Now().UTC() },
		state: persistedState{
			Version:     stateVersion,
			Assignments: map[string][]string{},
			Scopes:      map[string]persistedScope{},
		},
	}
	for _, scope := range scopes {
		id := strings.TrimSpace(scope.ID)
		if id == "" {
			continue
		}
		scope.ID = id
		scope.Domains = normalizeDomains(scope.Domains)
		p.scopes[id] = scope
		p.ensureScopeLocked(id)
	}
	if p.path == "" {
		return p, nil
	}
	raw, err := media.ReadBoundedFile(p.path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return p, nil
		}
		return nil, fmt.Errorf("read cookie usage registry: %w", err)
	}
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p.state); err != nil {
		return nil, fmt.Errorf("parse cookie usage registry: %w", err)
	}
	if p.state.Version == 0 {
		p.state.Version = stateVersion
	}
	if p.state.Version != stateVersion {
		return nil, fmt.Errorf("unsupported cookie usage registry version %d", p.state.Version)
	}
	p.normalizeStateLocked()
	return p, nil
}

func (p *Pool) SetAlertFunc(alert AlertFunc) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.alert = alert
	p.mu.Unlock()
}

func (p *Pool) Scopes() []Scope {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Scope, 0, len(p.scopes))
	for _, scope := range p.scopes {
		scope.Domains = append([]string(nil), scope.Domains...)
		out = append(out, scope)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (p *Pool) SetScopes(cookieID string, scopes []string) error {
	if p == nil {
		return errors.New("cookie pool is unavailable")
	}
	cookieID = strings.TrimSpace(cookieID)
	if cookieID == "" {
		return errors.New("cookie id is required")
	}
	files, err := p.resolve()
	if err != nil {
		return fmt.Errorf("list cookie files: %w", err)
	}
	file, found := findFile(files, cookieID)
	if !found || !file.Present {
		return fmt.Errorf("cookie %q is not configured", cookieID)
	}

	cleanScopes, err := p.validateScopes(file, scopes)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	previousState := clonePersistedState(p.state)
	previousScopes := append([]string(nil), p.state.Assignments[cookieID]...)
	p.state.Assignments[cookieID] = cleanScopes
	configuredScopes := append(previousScopes, cleanScopes...)
	if len(cleanScopes) == 0 {
		for scopeID, scope := range p.scopes {
			if fileCompatible(file.Path, scope.Domains) {
				configuredScopes = append(configuredScopes, scopeID)
			}
		}
	}
	for _, scopeID := range configuredScopes {
		p.ensureScopeLocked(scopeID)
		state := p.state.Scopes[scopeID]
		state.Configured = true
		if state.Cookies == nil {
			state.Cookies = map[string]UsageState{}
		}
		if contains(cleanScopes, scopeID) {
			if _, exists := state.Cookies[cookieID]; !exists {
				state.Cookies[cookieID] = UsageState{Status: StatusReady}
			}
		} else {
			delete(state.Cookies, cookieID)
		}
		p.state.Scopes[scopeID] = state
	}
	if err := p.saveLocked(); err != nil {
		p.state = previousState
		return err
	}
	return nil
}

func clonePersistedState(in persistedState) persistedState {
	out := persistedState{Version: in.Version, Migrated: in.Migrated, Assignments: make(map[string][]string, len(in.Assignments)), Scopes: make(map[string]persistedScope, len(in.Scopes))}
	for cookieID, scopes := range in.Assignments {
		out.Assignments[cookieID] = append([]string(nil), scopes...)
	}
	for scopeID, scope := range in.Scopes {
		clone := persistedScope{Cursor: scope.Cursor, Configured: scope.Configured, Cookies: make(map[string]UsageState, len(scope.Cookies))}
		for cookieID, state := range scope.Cookies {
			clone.Cookies[cookieID] = state
		}
		out.Scopes[scopeID] = clone
	}
	return out
}

func (p *Pool) Migrate(assignments map[string][]string) error {
	if p == nil {
		return errors.New("cookie pool is unavailable")
	}
	files, err := p.resolve()
	if err != nil {
		return fmt.Errorf("list cookie files: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Migrated {
		return nil
	}
	for cookieID, scopes := range assignments {
		file, found := findFile(files, cookieID)
		if !found || !file.Present {
			continue
		}
		valid, validationErr := p.validateScopesLocked(file, scopes)
		if validationErr != nil {
			continue
		}
		p.state.Assignments[cookieID] = valid
		for _, scopeID := range valid {
			p.ensureScopeLocked(scopeID)
			state := p.state.Scopes[scopeID]
			if state.Cookies == nil {
				state.Cookies = map[string]UsageState{}
			}
			if _, exists := state.Cookies[cookieID]; !exists {
				state.Cookies[cookieID] = UsageState{Status: StatusReady}
			}
			p.state.Scopes[scopeID] = state
		}
	}
	p.state.Migrated = true
	return p.saveLocked()
}

func (p *Pool) Acquire(ctx context.Context, scopeID string) (Lease, error) {
	if p == nil {
		return Lease{}, errors.New("cookie pool is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	files, err := p.resolve()
	if err != nil {
		return Lease{}, fmt.Errorf("list cookie files: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	scopeID = strings.TrimSpace(scopeID)
	scope, found := p.scopes[scopeID]
	if !found {
		return Lease{}, fmt.Errorf("cookie usage scope %q is not configured", scopeID)
	}
	assigned := p.state.Assignments[scopeID]
	// The durable format is cookie -> scopes; derive this scope's candidates.
	assigned = p.cookieIDsForScopeLocked(scopeID)
	if len(assigned) == 0 {
		return Lease{}, fmt.Errorf("no available cookie for scope %q", scopeID)
	}
	sort.Strings(assigned)
	fileByID := make(map[string]File, len(files))
	for _, file := range files {
		if file.Present {
			fileByID[file.ID] = file
		}
	}
	// A shared general file can appear through several compatibility aliases.
	// Treat it as one physical cookie and prefer its non-fallback descriptor so
	// one round-robin step cannot select the same file twice.
	deduped := make([]string, 0, len(assigned))
	pathIndex := map[string]int{}
	for _, cookieID := range assigned {
		file, exists := fileByID[cookieID]
		if !exists {
			continue
		}
		pathKey := filepath.Clean(file.Path)
		if index, exists := pathIndex[pathKey]; exists {
			currentID := deduped[index]
			current := fileByID[currentID]
			if current.UsingFallback && !file.UsingFallback {
				deduped[index] = cookieID
			}
			continue
		}
		pathIndex[pathKey] = len(deduped)
		deduped = append(deduped, cookieID)
	}
	assigned = deduped
	state := p.state.Scopes[scopeID]
	start := state.Cursor
	if start < 0 || start >= len(assigned) {
		start = 0
	}
	now := p.currentTime()
	for offset := 0; offset < len(assigned); offset++ {
		index := (start + offset) % len(assigned)
		cookieID := assigned[index]
		file, exists := fileByID[cookieID]
		if !exists || !fileCompatible(file.Path, scope.Domains) {
			continue
		}
		cookieState := state.Cookies[cookieID]
		if cookieState.Status == StatusDisabled {
			continue
		}
		if cookieState.Status == StatusCooling && cookieState.CooldownUntil.After(now) {
			continue
		}
		if cookieState.Status == StatusCooling {
			cookieState.Status = StatusReady
			cookieState.CooldownUntil = time.Time{}
			state.Cookies[cookieID] = cookieState
		}
		state.Cursor = (index + 1) % len(assigned)
		p.state.Scopes[scopeID] = state
		if err := p.saveLocked(); err != nil {
			return Lease{}, err
		}
		return Lease{ScopeID: scopeID, CookieID: cookieID, Path: file.Path}, nil
	}
	return Lease{}, fmt.Errorf("no available cookie for scope %q", scopeID)
}

// AcquireSingle returns exactly one physical cookie for a scope and never
// advances the round-robin cursor. Instagram uses this mode so an auth/risk
// failure cannot silently fall through to another account/session.
func (p *Pool) AcquireSingle(ctx context.Context, scopeID string) (Lease, error) {
	if p == nil {
		return Lease{}, errors.New("cookie pool is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Lease{}, err
	}
	files, err := p.resolve()
	if err != nil {
		return Lease{}, fmt.Errorf("list cookie files: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	scopeID = strings.TrimSpace(scopeID)
	scope, found := p.scopes[scopeID]
	if !found {
		return Lease{}, fmt.Errorf("cookie usage scope %q is not configured", scopeID)
	}
	ids := p.cookieIDsForScopeLocked(scopeID)
	sort.Strings(ids)
	fileByID := make(map[string]File, len(files))
	for _, file := range files {
		if file.Present {
			fileByID[file.ID] = file
		}
	}
	physical := make([]string, 0, len(ids))
	seenPaths := map[string]string{}
	for _, cookieID := range ids {
		file, exists := fileByID[cookieID]
		if !exists || !fileCompatible(file.Path, scope.Domains) {
			continue
		}
		pathKey := filepath.Clean(file.Path)
		if previous, exists := seenPaths[pathKey]; exists {
			if fileByID[previous].UsingFallback && !file.UsingFallback {
				for i := range physical {
					if physical[i] == previous {
						physical[i] = cookieID
						break
					}
				}
				seenPaths[pathKey] = cookieID
			}
			continue
		}
		seenPaths[pathKey] = cookieID
		physical = append(physical, cookieID)
	}
	if len(physical) == 0 {
		return Lease{}, fmt.Errorf("no cookie is assigned to fixed scope %q", scopeID)
	}
	// Deterministic default selection for a fixed scope: never round-robin and
	// never abort when more than one compatible session is assigned. Instagram
	// keeps one stable session so an auth/risk failure can never silently switch
	// accounts; if an operator assigns several, pick the first healthy one in
	// stable sorted order instead of failing the whole task with
	// "select exactly one".
	cookieID := ""
	for _, id := range physical {
		state := p.state.Scopes[scopeID].Cookies[id]
		if state.Status == StatusDisabled || state.Status == StatusCooling {
			continue
		}
		cookieID = id
		break
	}
	if cookieID == "" {
		return Lease{}, fmt.Errorf("cookie for fixed scope %q is paused and requires manual recovery", scopeID)
	}
	file := fileByID[cookieID]
	return Lease{ScopeID: scopeID, CookieID: cookieID, Path: file.Path}, nil
}

// AcquireSingleIfUnique returns a lease only when EXACTLY ONE healthy,
// compatible physical session is assigned to the scope. Callers use this to
// keep cookie use OFF by default: zero sessions fall through to a cookie-free
// path, and more than one must not silently pick an arbitrary account (switch
// risk). It never advances the round-robin cursor.
func (p *Pool) AcquireSingleIfUnique(ctx context.Context, scopeID string) (Lease, bool, error) {
	if p == nil {
		return Lease{}, false, errors.New("cookie pool is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Lease{}, false, err
	}
	files, err := p.resolve()
	if err != nil {
		return Lease{}, false, fmt.Errorf("list cookie files: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	scopeID = strings.TrimSpace(scopeID)
	scope, found := p.scopes[scopeID]
	if !found {
		return Lease{}, false, fmt.Errorf("cookie usage scope %q is not configured", scopeID)
	}
	ids := p.cookieIDsForScopeLocked(scopeID)
	sort.Strings(ids)
	fileByID := make(map[string]File, len(files))
	for _, file := range files {
		if file.Present {
			fileByID[file.ID] = file
		}
	}
	seenPaths := map[string]struct{}{}
	healthy := make([]string, 0, 2)
	now := p.currentTime()
	for _, cookieID := range ids {
		file, exists := fileByID[cookieID]
		if !exists || !fileCompatible(file.Path, scope.Domains) {
			continue
		}
		pathKey := filepath.Clean(file.Path)
		if _, dup := seenPaths[pathKey]; dup {
			continue
		}
		seenPaths[pathKey] = struct{}{}
		state := p.state.Scopes[scopeID].Cookies[cookieID]
		if state.Status == StatusDisabled {
			continue
		}
		if state.Status == StatusCooling && state.CooldownUntil.After(now) {
			continue
		}
		healthy = append(healthy, cookieID)
	}
	if len(healthy) != 1 {
		return Lease{}, false, nil
	}
	file := fileByID[healthy[0]]
	return Lease{ScopeID: scopeID, CookieID: healthy[0], Path: file.Path}, true, nil
}

func (p *Pool) Report(ctx context.Context, lease Lease, outcome string, retryAfter time.Duration) error {
	if p == nil {
		return errors.New("cookie pool is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	scopeID := strings.TrimSpace(lease.ScopeID)
	cookieID := strings.TrimSpace(lease.CookieID)
	if scopeID == "" || cookieID == "" {
		return errors.New("cookie lease is incomplete")
	}
	p.mu.Lock()
	state, found := p.state.Scopes[scopeID]
	if !found || !contains(p.state.Assignments[cookieID], scopeID) {
		p.mu.Unlock()
		return fmt.Errorf("cookie lease %q is not assigned to scope %q", cookieID, scopeID)
	}
	if state.Cookies == nil {
		state.Cookies = map[string]UsageState{}
	}
	cookieState := state.Cookies[cookieID]
	if cookieState.Status == "" {
		cookieState.Status = StatusReady
	}
	now := p.currentTime()
	alertEvent := ""
	alertMessage := ""
	switch strings.TrimSpace(outcome) {
	case OutcomeSuccess:
		cookieState = UsageState{Status: StatusReady, UpdatedAt: now}
	case OutcomeRateLimited:
		if isInstagramScopeID(scopeID) {
			wasDisabled := cookieState.Status == StatusDisabled
			cookieState.FailureStreak++
			cookieState.Status = StatusDisabled
			cookieState.CooldownUntil = time.Time{}
			cookieState.LastError = OutcomeRateLimited
			cookieState.UpdatedAt = now
			if !wasDisabled {
				alertEvent = "cookie.instagram_paused"
				alertMessage = fmt.Sprintf("Instagram Cookie 用途触发限流：%s / %s，已暂停并等待人工恢复", scopeID, cookieID)
			}
			break
		}
		cookieState.FailureStreak++
		level := cookieState.FailureStreak
		if level > len(rateLimitCooldowns) {
			level = len(rateLimitCooldowns)
		}
		until := now.Add(rateLimitCooldowns[level-1])
		if retryAfter > 0 && now.Add(retryAfter).After(until) {
			until = now.Add(retryAfter)
		}
		cookieState.Status = StatusCooling
		cookieState.CooldownUntil = until
		cookieState.LastError = OutcomeRateLimited
		cookieState.UpdatedAt = now
		if cookieState.AlertLevel < level {
			cookieState.AlertLevel = level
			alertEvent = "cookie.rate_limited"
			alertMessage = fmt.Sprintf("Cookie 用途限流：%s / %s，进入第 %d 级冷却（至 %s）", scopeID, cookieID, level, until.Format(time.RFC3339))
		}
	case OutcomeAuthRequired:
		wasDisabled := cookieState.Status == StatusDisabled
		cookieState.Status = StatusDisabled
		cookieState.CooldownUntil = time.Time{}
		cookieState.LastError = OutcomeAuthRequired
		cookieState.UpdatedAt = now
		if !wasDisabled {
			alertEvent = "cookie.auth_required"
			alertMessage = fmt.Sprintf("Cookie 需要重新登录：%s / %s，已仅在当前用途停用", scopeID, cookieID)
		}
	case OutcomeRiskStop, OutcomeSourceChanged:
		if isInstagramScopeID(scopeID) {
			wasDisabled := cookieState.Status == StatusDisabled
			cookieState.Status = StatusDisabled
			cookieState.CooldownUntil = time.Time{}
			cookieState.LastError = strings.TrimSpace(outcome)
			cookieState.UpdatedAt = now
			if !wasDisabled {
				alertEvent = "cookie.instagram_paused"
				alertMessage = fmt.Sprintf("Instagram Cookie 用途已暂停：%s / %s / %s，等待人工恢复", scopeID, cookieID, outcome)
			}
			break
		}
		cookieState.LastError = strings.TrimSpace(outcome)
		cookieState.UpdatedAt = now
	default:
		cookieState.LastError = strings.TrimSpace(outcome)
		cookieState.UpdatedAt = now
	}
	state.Cookies[cookieID] = cookieState
	p.state.Scopes[scopeID] = state
	if err := p.saveLocked(); err != nil {
		p.mu.Unlock()
		return err
	}
	alert := p.alert
	p.mu.Unlock()
	if alert != nil && alertEvent != "" {
		return alert(ctx, alertEvent, alertMessage)
	}
	return nil
}

func (p *Pool) Recover(scopeID, cookieID string) error {
	if p == nil {
		return errors.New("cookie pool is unavailable")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	state, found := p.state.Scopes[strings.TrimSpace(scopeID)]
	if !found || !contains(p.state.Assignments[strings.TrimSpace(cookieID)], strings.TrimSpace(scopeID)) {
		return fmt.Errorf("cookie lease %q is not assigned to scope %q", cookieID, scopeID)
	}
	if state.Cookies == nil {
		state.Cookies = map[string]UsageState{}
	}
	state.Cookies[cookieID] = UsageState{Status: StatusReady, UpdatedAt: p.currentTime()}
	p.state.Scopes[scopeID] = state
	return p.saveLocked()
}

func (p *Pool) RemoveIDs(ids []string) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		delete(p.state.Assignments, id)
		for scopeID, scope := range p.state.Scopes {
			delete(scope.Cookies, id)
			p.state.Scopes[scopeID] = scope
		}
	}
	return p.saveLocked()
}

func (p *Pool) Metadata(cookieID string) UsageMetadata {
	if p == nil {
		return UsageMetadata{}
	}
	files, err := p.resolve()
	if err != nil {
		return UsageMetadata{}
	}
	file, found := findFile(files, strings.TrimSpace(cookieID))
	if !found || !file.Present {
		return UsageMetadata{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	metadata := UsageMetadata{ScopeStates: map[string]UsageState{}}
	for scopeID, scope := range p.scopes {
		if fileCompatible(file.Path, scope.Domains) {
			metadata.CompatibleScopes = append(metadata.CompatibleScopes, scopeID)
		}
		if !contains(p.state.Assignments[cookieID], scopeID) {
			continue
		}
		metadata.SelectedScopes = append(metadata.SelectedScopes, scopeID)
		if state, ok := p.state.Scopes[scopeID].Cookies[cookieID]; ok {
			metadata.ScopeStates[scopeID] = state
		}
	}
	sort.Strings(metadata.SelectedScopes)
	sort.Strings(metadata.CompatibleScopes)
	if len(metadata.ScopeStates) == 0 {
		metadata.ScopeStates = nil
	}
	return metadata
}

// HasAssignments reports whether a scope has an explicit user or migration
// binding. Callers use this to retain the legacy static CookieRef fallback for
// sources that have not yet been configured in the new UI.
func (p *Pool) HasAssignments(scopeID string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.cookieIDsForScopeLocked(strings.TrimSpace(scopeID))) > 0
}

// HasExplicitScope reports whether the user has saved a choice for a scope.
// It is separate from HasAssignments so an explicitly empty selection cannot
// silently fall back to a legacy static CookieRef.
func (p *Pool) HasExplicitScope(scopeID string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state.Scopes[strings.TrimSpace(scopeID)].Configured
}

func (p *Pool) currentTime() time.Time {
	if p.now == nil {
		return time.Now().UTC()
	}
	return p.now().UTC()
}

func (p *Pool) validateScopes(file File, scopes []string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.validateScopesLocked(file, scopes)
}

func (p *Pool) validateScopesLocked(file File, scopes []string) ([]string, error) {
	seen := map[string]struct{}{}
	clean := make([]string, 0, len(scopes))
	for _, rawID := range scopes {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		scope, found := p.scopes[id]
		if !found {
			return nil, fmt.Errorf("cookie usage scope %q is not configured", id)
		}
		if !fileCompatible(file.Path, scope.Domains) {
			return nil, fmt.Errorf("cookie %q is incompatible with scope %q", file.ID, id)
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	sort.Strings(clean)
	return clean, nil
}

func (p *Pool) cookieIDsForScopeLocked(scopeID string) []string {
	ids := []string{}
	for cookieID, scopes := range p.state.Assignments {
		if contains(scopes, scopeID) {
			ids = append(ids, cookieID)
		}
	}
	return ids
}

func (p *Pool) ensureScopeLocked(scopeID string) {
	state := p.state.Scopes[scopeID]
	if state.Cookies == nil {
		state.Cookies = map[string]UsageState{}
	}
	p.state.Scopes[scopeID] = state
}

func (p *Pool) normalizeStateLocked() {
	if p.state.Assignments == nil {
		p.state.Assignments = map[string][]string{}
	}
	if p.state.Scopes == nil {
		p.state.Scopes = map[string]persistedScope{}
	}
	for scopeID := range p.scopes {
		p.ensureScopeLocked(scopeID)
	}
}

func (p *Pool) saveLocked() error {
	if p.path == "" {
		return nil
	}
	p.state.Version = stateVersion
	data, err := json.MarshalIndent(p.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode cookie usage registry: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return fmt.Errorf("create cookie usage registry directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p.path), ".cookie-usage-*.tmp")
	if err != nil {
		return fmt.Errorf("create cookie usage registry temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, p.path); err != nil {
		if removeErr := os.Remove(p.path); removeErr != nil && !os.IsNotExist(removeErr) {
			return err
		}
		if err := os.Rename(tmpPath, p.path); err != nil {
			return err
		}
	}
	return nil
}

func findFile(files []File, id string) (File, bool) {
	for _, file := range files {
		if file.ID == id {
			return file, true
		}
	}
	return File{}, false
}

func fileCompatible(path string, domains []string) bool {
	if strings.TrimSpace(path) == "" || len(domains) == 0 {
		return false
	}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return false
	}
	return ValidateNetscapeCookieForDomains(raw, domains) == nil
}

func ValidateNetscapeCookieForDomains(raw []byte, domains []string) error {
	allowed := normalizeDomains(domains)
	if len(allowed) == 0 {
		return errors.New("cookie site domains are not configured")
	}
	cookies, err := ParseNetscapeCookieFile(raw)
	if err != nil {
		return err
	}
	matched := false
	for _, cookie := range cookies {
		domain := strings.ToLower(strings.TrimPrefix(cookie.Domain, "."))
		domainMatched := false
		for _, allowedDomain := range allowed {
			if domain == allowedDomain || strings.HasSuffix(domain, "."+allowedDomain) {
				matched = true
				domainMatched = true
				break
			}
		}
		if !domainMatched {
			return errors.New("cookie file contains a domain outside the selected site")
		}
	}
	if !matched {
		return errors.New("cookie file does not contain a supported site cookie")
	}
	return nil
}

func normalizeDomains(domains []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(domains))
	for _, raw := range domains {
		domain := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "."))
		if domain == "" {
			continue
		}
		if _, exists := seen[domain]; exists {
			continue
		}
		seen[domain] = struct{}{}
		out = append(out, domain)
	}
	sort.Strings(out)
	return out
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

var retryAfterPattern = regexp.MustCompile(`(?i)\bretry[- ]after\s*[:=]?\s*(\d+)\s*(seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h)?`)

// ClassifyFailure turns bounded tool/HTTP text into a non-sensitive pool
// outcome. The raw text is never persisted or sent in an alert.
func ClassifyFailure(raw string) string {
	lowered := strings.ToLower(raw)
	if strings.Contains(lowered, "429") || strings.Contains(lowered, "rate limit") || strings.Contains(lowered, "too many request") {
		return OutcomeRateLimited
	}
	if strings.Contains(lowered, "challenge_required") || strings.Contains(lowered, "challenge required") || strings.Contains(lowered, "checkpoint_required") || strings.Contains(lowered, "checkpoint required") || strings.Contains(lowered, "checkpointed") {
		return OutcomeRiskStop
	}
	if strings.Contains(lowered, "graphql") && (strings.Contains(lowered, "error") || strings.Contains(lowered, "failed") || strings.Contains(lowered, "invalid") || strings.Contains(lowered, "unexpected") || strings.Contains(lowered, "schema")) {
		return OutcomeSourceChanged
	}
	if strings.Contains(lowered, "401") || strings.Contains(lowered, "403") || strings.Contains(lowered, "unauthorized") || strings.Contains(lowered, "forbidden") || strings.Contains(lowered, "login_required") || strings.Contains(lowered, "login required") || strings.Contains(lowered, "authentication required") || strings.Contains(lowered, "re-login") || strings.Contains(lowered, "重新登录") {
		return OutcomeAuthRequired
	}
	return OutcomeFailed
}

func isInstagramScopeID(scopeID string) bool {
	scopeID = strings.ToLower(strings.TrimSpace(scopeID))
	return scopeID == "download.instagram" || strings.HasPrefix(scopeID, "collector:instagram:")
}

// RetryAfterFromText accepts common Retry-After and tool diagnostic forms.
// Bare values follow the HTTP header convention and are seconds.
func RetryAfterFromText(raw string) time.Duration {
	match := retryAfterPattern.FindStringSubmatch(raw)
	if len(match) < 2 {
		return 0
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || value <= 0 {
		return 0
	}
	multiplier := time.Second
	switch strings.ToLower(strings.TrimSpace(match[2])) {
	case "m", "min", "mins", "minute", "minutes":
		multiplier = time.Minute
	case "h", "hr", "hrs", "hour", "hours":
		multiplier = time.Hour
	}
	if value > int64((24*time.Hour)/multiplier) {
		return 24 * time.Hour
	}
	return time.Duration(value) * multiplier
}

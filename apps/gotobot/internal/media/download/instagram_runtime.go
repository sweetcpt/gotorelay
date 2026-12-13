package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/store"
)

// InstagramPoolRequest is a fixed source binding and operation. Callers may
// request discovery or a download but cannot switch accounts on failure.
type InstagramPoolRequest struct {
	Source            string
	Operation         string
	DiscoveryInterval time.Duration
}

// InstagramPoolRuntime owns the shared state of discovery and downloads.
// A single runtime instance is injected into both independent Go subsystems.
type InstagramPoolRuntime struct {
	store        *store.Store
	manifestPath string
	runner       func(context.Context, string, ...string) (ExecResult, error)
	minDelay     time.Duration
	maxDelay     time.Duration
}

// InstagramPoolOutcomeError carries only a bounded code, not provider output.
type InstagramPoolOutcomeError struct{ Code string }

func (e *InstagramPoolOutcomeError) Error() string       { return "instagram_pool_" + e.Code }
func (e *InstagramPoolOutcomeError) PoolOutcome() string { return e.Code }

func (p *InstagramPoolRuntime) ManifestPath() string {
	if p == nil {
		return ""
	}
	return p.manifestPath
}

func NewInstagramPoolRuntime(database *store.Store, manifest string) (*InstagramPoolRuntime, error) {
	if database == nil || !filepath.IsAbs(manifest) {
		return nil, errors.New("Instagram SQLite pool and absolute manifest path required")
	}
	return &InstagramPoolRuntime{store: database, manifestPath: filepath.Clean(manifest), runner: runInstagramCommand, minDelay: 30 * time.Second, maxDelay: 60 * time.Second}, nil
}

// SetRequestSpacing configures global cooldown at startup; 0/0 is for tests.
func (p *InstagramPoolRuntime) SetRequestSpacing(low, high time.Duration) error {
	if p == nil || low < 0 || high < low || high > time.Hour {
		return errors.New("Instagram pool pacing invalid")
	}
	p.minDelay, p.maxDelay = low, high
	return nil
}

func runInstagramCommand(ctx context.Context, executable string, args ...string) (ExecResult, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: 8 * 1024 * 1024, MaxStderrBytes: 32 * 1024,
		ResourceWeight: 20,
	}, executable, args...)
	return ExecResult{Stdout: result.Stdout, Stderr: result.Stderr}, err
}

type instagramPoolManifest struct {
	CookieDir        string `json:"cookie_dir"`
	StateFile        string `json:"state_file"`
	ResumeGeneration int64  `json:"resume_generation"`
	Accounts         []struct {
		ID               string `json:"id"`
		Cookie           string `json:"cookie"`
		ResumeGeneration int64  `json:"resume_generation"`
	} `json:"accounts"`
	Bindings map[string]string `json:"bindings"`
}

type instagramPoolAccount struct {
	id, cookie, fingerprint string
	generation              int64
}

func (p *InstagramPoolRuntime) chooseAccount(source string) (instagramPoolManifest, instagramPoolAccount, error) {
	var m instagramPoolManifest
	raw, err := media.ReadBoundedFile(p.manifestPath, 1024*1024)
	if err != nil {
		return m, instagramPoolAccount{}, errors.New("Instagram pool manifest unavailable")
	}
	if err = json.Unmarshal(raw, &m); err != nil {
		return m, instagramPoolAccount{}, errors.New("Instagram pool manifest invalid")
	}
	if !filepath.IsAbs(m.CookieDir) || !filepath.IsAbs(m.StateFile) || m.ResumeGeneration < 0 || len(m.Accounts) == 0 {
		return m, instagramPoolAccount{}, errors.New("Instagram pool paths or generations invalid")
	}
	directory := filepath.Clean(m.CookieDir)
	state := filepath.Clean(m.StateFile)
	if state == p.manifestPath || state == directory || strings.HasPrefix(state, directory+string(filepath.Separator)) {
		return m, instagramPoolAccount{}, errors.New("Instagram pool state path invalid")
	}
	options := make(map[string]instagramPoolAccount, len(m.Accounts))
	seenIdentities := make(map[string]bool)
	for _, entry := range m.Accounts {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`).MatchString(entry.ID) || entry.ResumeGeneration < 0 || options[entry.ID].id != "" ||
			filepath.Base(entry.Cookie) != entry.Cookie || !strings.HasSuffix(entry.Cookie, ".cookies") {
			return m, instagramPoolAccount{}, errors.New("Instagram pool account invalid")
		}
		path := filepath.Join(directory, entry.Cookie)
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() {
			return m, instagramPoolAccount{}, errors.New("Instagram pool Cookie unavailable")
		}
		cookieRaw, e := media.ReadBoundedFile(path, 1024*1024)
		if e != nil {
			return m, instagramPoolAccount{}, errors.New("Instagram pool Cookie unavailable")
		}
		identity := ""
		expires := int64(-1)
		foundIdentities := make(map[string]bool)
		for _, row := range strings.Split(string(cookieRaw), "\n") {
			row = strings.TrimPrefix(row, "#HttpOnly_")
			fields := strings.Split(strings.TrimSpace(row), "\t")
			if len(fields) != 7 || strings.TrimPrefix(strings.ToLower(fields[0]), ".") != "instagram.com" {
				continue
			}
			if fields[5] == "ds_user_id" && regexp.MustCompile(`^[0-9]+$`).MatchString(fields[6]) {
				foundIdentities[fields[6]] = true
				identity = fields[6]
			}
			if fields[5] == "sessionid" && fields[6] != "" {
				if _, e := fmt.Sscan(fields[4], &expires); e != nil {
					return m, instagramPoolAccount{}, errors.New("Instagram pool Cookie expiration invalid")
				}
			}
		}
		if identity == "" || len(foundIdentities) != 1 || expires < 0 || (expires != 0 && expires <= time.Now().Unix()) || seenIdentities[identity] {
			return m, instagramPoolAccount{}, errors.New("Instagram pool Cookie identity or expiration invalid")
		}
		seenIdentities[identity] = true
		digest := sha256.Sum256([]byte(identity))
		options[entry.ID] = instagramPoolAccount{id: entry.ID, cookie: path, fingerprint: hex.EncodeToString(digest[:]), generation: entry.ResumeGeneration}
	}
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" {
		return m, instagramPoolAccount{}, errors.New("Instagram source missing")
	}
	bindings := make(map[string]string, len(m.Bindings))
	for raw, id := range m.Bindings {
		key := strings.ToLower(strings.TrimSpace(raw))
		if key == "" || bindings[key] != "" || id == "" || options[id].id == "" {
			return m, instagramPoolAccount{}, errors.New("Instagram pool binding is invalid or ambiguous")
		}
		bindings[key] = id
	}
	m.Bindings = bindings
	selected := m.Bindings[source]
	if selected == "" {
		// Keep Python's HRW binding so an account never changes on a retry.
		var best [32]byte
		for id := range options {
			key := sha256.Sum256([]byte(source + "\x00" + id))
			if selected == "" || strings.Compare(string(key[:]), string(best[:])) > 0 {
				selected = id
				best = key
			}
		}
	}
	account, ok := options[selected]
	if !ok {
		return m, instagramPoolAccount{}, errors.New("Instagram pool binding is invalid")
	}
	return m, account, nil
}

// Re-read under the shared lock before touching either generation store.
// A concurrent profile edit must not silently change the selected login.
func (p *InstagramPoolRuntime) verifyLockedBinding(source string, before instagramPoolManifest, account instagramPoolAccount) error {
	current, selected, err := p.chooseAccount(source)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, current) || account != selected {
		return errors.New("Instagram binding changed during admission")
	}
	return nil
}

// RunInstagram is the collector injection interface, retaining bounded
// stdout for gallery-dl JSON parsing without exposing Cookie details.
func (p *InstagramPoolRuntime) RunInstagram(ctx context.Context, source, operation string, interval time.Duration, executable string, args ...string) (string, error) {
	out, err := p.Run(ctx, InstagramPoolRequest{Source: source, Operation: operation, DiscoveryInterval: interval}, executable, args...)
	if err != nil {
		return "", err
	}
	return out.Stdout, nil
}

// Fail closed on an old Python pool's durable pause or unfinished operation.
// Python uses the same lockfile; we inspect its state while owning that lock.
func verifyLegacyPoolState(path string, generation int64, account string, accountGeneration int64) error {
	raw, err := media.ReadBoundedFile(path, 1024*1024)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("Instagram legacy pool state unavailable")
	}
	var state struct {
		Version    int             `json:"version"`
		Generation int64           `json:"generation"`
		Pause      string          `json:"pause"`
		InFlight   json.RawMessage `json:"in_flight"`
		Accounts   map[string]struct {
			Generation int64 `json:"generation"`
			Blocked    bool  `json:"blocked"`
		} `json:"accounts"`
	}
	if err = json.Unmarshal(raw, &state); err != nil || state.Version != 1 || state.Generation != generation || state.Accounts == nil {
		return errors.New("Instagram legacy pool generation or state is incompatible")
	}
	if state.Pause != "" || (len(state.InFlight) > 0 && string(state.InFlight) != "null") {
		return errors.New("Instagram legacy pool remains paused or interrupted")
	}
	if saved, ok := state.Accounts[account]; ok && (saved.Blocked || saved.Generation != accountGeneration) {
		return errors.New("Instagram legacy account remains blocked or stale")
	}
	return nil
}

// Run applies SQLite admission, stable Cookie binding, and a persistent claim
// to an actual short-lived gallery-dl command. Result is bounded and sanitized.
// Failure classifications are fixed code values; raw stderr is never returned.
func (p *InstagramPoolRuntime) Run(ctx context.Context, req InstagramPoolRequest, executable string, args ...string) (ExecResult, error) {
	if p == nil || p.store == nil {
		return ExecResult{}, errors.New("Instagram pool runtime unavailable")
	}
	if !strings.HasPrefix(req.Operation, "download:") && !strings.HasPrefix(req.Operation, "discover:") {
		return ExecResult{}, errors.New("Instagram operation invalid")
	}
	if executable == "" {
		return ExecResult{}, errors.New("gallery-dl unavailable")
	}
	for _, arg := range args {
		if arg == "--cookies" || arg == "--cookies-from-browser" || strings.HasPrefix(arg, "--cookies=") {
			return ExecResult{}, errors.New("caller Cookie override rejected")
		}
	}
	manifest, account, err := p.chooseAccount(req.Source)
	if err != nil {
		return ExecResult{}, err
	}
	if err = os.MkdirAll(filepath.Dir(manifest.StateFile), 0700); err != nil {
		return ExecResult{}, errors.New("Instagram pool state directory unavailable")
	}
	unlock, err := lockInstagramLegacyPool(ctx, manifest.StateFile)
	if err != nil {
		return ExecResult{}, err
	}
	defer unlock()
	if err = p.verifyLockedBinding(req.Source, manifest, account); err != nil {
		return ExecResult{}, err
	}
	if err = verifyLegacyPoolState(manifest.StateFile, manifest.ResumeGeneration, account.id, account.generation); err != nil {
		return ExecResult{}, err
	}
	const pool = "instagram_shared"
	state, err := p.store.EnsurePlatformSession(ctx, pool, manifest.ResumeGeneration)
	if err != nil {
		return ExecResult{}, err
	}
	saved, err := p.store.EnsurePlatformAccount(ctx, pool, account.id, account.fingerprint, account.generation)
	if err != nil {
		return ExecResult{}, err
	}
	if state.Generation != manifest.ResumeGeneration || saved.Generation != account.generation {
		return ExecResult{}, errors.New("Instagram generation stale or requires explicit recovery")
	}
	if err = p.store.CheckPlatformAccount(ctx, pool, account.id, account.fingerprint, manifest.ResumeGeneration, account.generation); err != nil {
		return ExecResult{}, err
	}
	originalState, err := loadInstagramLegacyBridge(manifest.StateFile, manifest.ResumeGeneration)
	if err != nil {
		return ExecResult{}, err
	}
	legacyState, err := beginInstagramLegacyBridge(manifest.StateFile, manifest.ResumeGeneration, account.id, req.Operation)
	if err != nil {
		return ExecResult{}, err
	}
	claim, err := p.store.ClaimPlatformSession(ctx, pool, account.id, account.fingerprint, manifest.ResumeGeneration, account.generation, req.Operation, req.DiscoveryInterval)
	if err != nil {
		// No external command was started; restore the pre-claim state while
		// still holding the Python-compatible pool lock.
		if restoreErr := persistInstagramLegacyBridge(manifest.StateFile, originalState); restoreErr != nil {
			return ExecResult{}, restoreErr
		}
		return ExecResult{}, err
	}
	completed := false
	defer func() {
		if !completed {
			_ = p.store.CompletePlatformSession(context.Background(), claim, true, 0)
		}
	}()
	// The validated binding inserts the only Cookie argument.
	command := append([]string{"--cookies", account.cookie, "-o", "extractor.cookies-update=false"}, args...)
	runner := p.runner
	if runner == nil {
		runner = runInstagramCommand
	}
	result, runErr := runner(ctx, executable, command...)
	outcome := ""
	if runErr != nil || strings.Contains(strings.ToLower(result.Stderr), "[error]") {
		combined := strings.ToLower(result.Stderr + "\n" + result.Stdout)
		switch {
		case strings.Contains(combined, "429") || strings.Contains(combined, "rate limited"):
			outcome = "rate_limited"
		case strings.Contains(combined, "challenge") || strings.Contains(combined, "checkpoint"):
			outcome = "challenge"
		case strings.Contains(combined, "login_required") || strings.Contains(combined, "401"):
			outcome = "auth_expired"
		case strings.Contains(combined, "403") || strings.Contains(combined, "access denied"):
			outcome = "access_denied"
		case strings.Contains(combined, "source changed"):
			outcome = "source_changed"
		}
	}
	if outcome == "auth_expired" {
		err = p.store.PausePlatformAccount(context.Background(), pool, account.id, manifest.ResumeGeneration, account.generation, outcome)
	}
	if outcome != "" && outcome != "auth_expired" {
		err = p.store.PausePlatformSession(context.Background(), pool, manifest.ResumeGeneration, outcome)
	}
	// On a failed pause write leave the legacy in-flight marker in place.
	// The deferred completion quarantines the lease instead of releasing it.
	if err != nil {
		return ExecResult{}, fmt.Errorf("persist Instagram pause: %w", err)
	}
	unconfirmed := errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled)
	// Any child termination not acknowledged by the runner stays quarantined.
	delay := p.minDelay
	if span := p.maxDelay - p.minDelay; span > 0 {
		delay += time.Duration(rand.Int63n(int64(span) + 1))
	}
	if e := p.store.CompletePlatformSession(context.Background(), claim, unconfirmed, delay); e != nil {
		return ExecResult{}, e
	}
	completed = true
	if err = finishInstagramLegacyBridge(manifest.StateFile, legacyState, account.id, account.generation, outcome, unconfirmed, time.Now().Add(delay)); err != nil {
		return ExecResult{}, err
	}
	if runErr != nil || strings.Contains(strings.ToLower(result.Stderr), "[error]") {
		if outcome != "" {
			return ExecResult{}, &InstagramPoolOutcomeError{Code: outcome}
		}
		return ExecResult{}, errors.New("Instagram gallery-dl failed")
	}
	return result, nil
}

// Package ops — MCP monitor read projections.
//
// This file provides read-only, safety-filtered projections of GotoBot's
// people / source / collector data for the GotoRelay MCP control plane
// (tasks MCP-003). It is a control-plane adapter only: it never triggers a
// crawl, verification, cookie check, owner switch, download, or delivery.
//
// Design rules (GPT COMMON.md 2026-11-24 second-batch decision):
//   - narrow read interfaces so in-memory fixtures can be injected in tests;
//   - explicit field whitelists — raw store structs (which may contain
//     account IDs, cookies, file paths, raw URLs) never cross this boundary;
//   - bounded output: default page 20, hard max 100, signed cursors bound to
//     the exact query, free text truncated and treated as untrusted data;
//   - freshness is reported separately from observed_at; absence of evidence
//     (cookie health, live state) is "unknown", never a fabricated positive.
//
// No HTTP route is registered here. A later, separately reviewed change wires
// these readers to /api/mcp/v1/monitor/* on the dedicated loopback listener.
package ops

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gotobot/internal/server/mcpquery/taskread"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gotobot/internal/collector"
)

// ---------------------------------------------------------------------------
// Shared control-plane primitives (reused by mcp_recording_read.go)
// ---------------------------------------------------------------------------

const (
	// MCPDefaultLimit is the conservative default page size.
	MCPDefaultLimit = 20
	// MCPMaxLimit is the hard upper bound; larger requests are rejected.
	MCPMaxLimit = 100
	// mcpMaxSafeText bounds any externally sourced free text.
	mcpMaxSafeText = 512
)

// MCPFreshness is the freshness classification of a snapshot. It is emitted
// independently of the caller's goal: "current" means the source updated_at is
// recent, "stale" means it is older than the threshold, "unknown" means there
// is no trustworthy timestamp or no evidence at all.
type MCPFreshness string

const (
	MCPFreshCurrent MCPFreshness = "current"
	MCPFreshStale   MCPFreshness = "stale"
	MCPFreshUnknown MCPFreshness = "unknown"
)

// mcpStaleAfter is the freshness window shared with the existing SHOWROOM
// readers (ops/showroom.go uses 10 minutes for file projections).
const mcpStaleAfter = 10 * time.Minute

// Envelope is the common success envelope required by COMMON.md. data is
// always a struct/slice (never a raw store object); observed_at is the server
// read moment, distinct from any upstream updated_at carried inside data.
type Envelope struct {
	APIVersion string       `json:"api_version"`
	Data       interface{}  `json:"data"`
	ObservedAt time.Time    `json:"observed_at"`
	Freshness  MCPFreshness `json:"freshness"`
}

// Page is a bounded, stable result page with an opaque server-issued cursor.
type Page struct {
	Items      interface{} `json:"items"`
	NextCursor string      `json:"next_cursor,omitempty"`
	Limit      int         `json:"limit"`
	Total      int         `json:"total,omitempty"`
}

// ErrMCPInvalidArgument is returned for invalid filter values or cursors.
var ErrMCPInvalidArgument = errors.New("invalid argument")

// mcpValidateLimit returns the effective limit, rejecting out-of-range values.
// Zero means "use the default".
func mcpValidateLimit(limit int) (int, error) {
	if limit < 0 || limit > MCPMaxLimit {
		return 0, fmt.Errorf("%w: limit must be between 1 and %d", ErrMCPInvalidArgument, MCPMaxLimit)
	}
	if limit == 0 {
		return MCPDefaultLimit, nil
	}
	return limit, nil
}

var (
	mcpCredentialPattern = regexp.MustCompile(`(?i)(?:bearer\s+\S+|(?:authorization|bearer|token|password|passwd|secret|api[_-]?key|sessionid|ds_user_id)\s*[:=]\s*\S+)`)
	mcpWinAbsPath        = regexp.MustCompile(`(?i)(?:^|[\s("])[a-z]:[\\/][^\s"']+`)
	mcpUnixAbsPath       = regexp.MustCompile(`(?:^|[\s(])/[^\s)\]"']+`)
	mcpSignedURLPattern  = regexp.MustCompile(`(?i)[?&](?:sig|signature|token|expires|x-amz-signature)=[^&\s]+`)
)

// mcpSafeText treats arbitrary upstream text as untrusted data: trims, masks
// obvious credential-shaped fragments, absolute paths and signed URL query
// parameters, then truncates. It is a best-effort guard, not a proof — field
// whitelists remain the primary safety mechanism.
func mcpSafeText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = mcpCredentialPattern.ReplaceAllString(s, "<redacted>")
	s = mcpSignedURLPattern.ReplaceAllString(s, "<redacted>")
	s = mcpWinAbsPath.ReplaceAllString(s, "<path>")
	s = mcpUnixAbsPath.ReplaceAllString(s, "<path>")
	if len(s) > mcpMaxSafeText {
		s = s[:mcpMaxSafeText]
	}
	return s
}

// A reader owns its immutable key. Alias derivation shares the taskread
// algorithm, so the same stable business identity can be joined across domains.
func mcpAlias(key, prefix, id string) string {
	if len(key) < 16 {
		return ""
	}
	return taskread.KeyedAlias([]byte(key), prefix, id)
}

// Only designated business display-name fields may use this projection.
// Never pass arbitrary external messages, paths, errors or credentials here.
func mcpDisplay(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len([]rune(raw)) > 80 || len(raw) > 240 || mcpCredentialPattern.MatchString(raw) || strings.ContainsAny(raw, ":/\\?&#%=+@") {
		return ""
	}
	digits := 0
	for _, c := range raw {
		if unicode.IsDigit(c) {
			digits++
		}
		if !(unicode.IsLetter(c) || unicode.IsMark(c) || unicode.IsDigit(c) || strings.ContainsRune(" _-.\u00b7\u30fb()\uff08\uff09\u2252\u2242\u2260\u2261\u2248\u2264\u2265\u00d7\u00f7\u00b1\u2212\u223c\u226a\u226b", c)) {
			return ""
		}
	}
	if digits >= 5 && digits*2 > len([]rune(raw)) {
		return ""
	}
	return raw
}
func mcpDisplayList(raw []string) []string {
	out := []string{}
	for _, v := range raw {
		if s := mcpDisplay(v); s != "" {
			out = append(out, s)
		}
		if len(out) >= 100 {
			break
		}
	}
	return out
}
func mcpPublicHandle(platform, raw string) string {
	// Handle is explicitly the runtime public locator, not an arbitrary account ID.
	if platform != "x" && platform != "instagram" && platform != "youtube" {
		return ""
	}
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if raw == "" || len(raw) > 64 {
		return ""
	}
	for _, c := range raw {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return ""
		}
	}
	return raw
}
func mcpEnum(raw string, allowed ...string) string {
	if raw == "" {
		return ""
	}
	for _, a := range allowed {
		if raw == a {
			return raw
		}
	}
	return "unknown"
}
func mcpPlatform(raw string) string {
	if mcpKnownPlatform(raw) || raw == "telegram" || raw == "bilibili" || raw == "acfun" || raw == "openlist" || raw == "qq" {
		return raw
	}
	if raw == "" {
		return ""
	}
	return "unknown"
}
func mcpTaskID(raw string) string {
	if raw == "" || len(raw) > 160 || strings.Contains(raw, "..") || raw == "." {
		return ""
	}
	for _, c := range raw {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:", c)) {
			return ""
		}
	}
	return raw
}

// mcpFreshness classifies an upstream timestamp against the shared window.
// A zero timestamp or a future timestamp is "unknown" (clock skew / missing
// evidence must not be presented as current).
func mcpFreshness(updatedAt time.Time, now time.Time) MCPFreshness {
	if updatedAt.IsZero() || updatedAt.After(now.Add(time.Minute)) {
		return MCPFreshUnknown
	}
	if now.Sub(updatedAt) > mcpStaleAfter {
		return MCPFreshStale
	}
	return MCPFreshCurrent
}

type mcpCursorPayload struct {
	Offset      int    `json:"o"`
	Fingerprint string `json:"f"`
	Expiry      int64  `json:"e"`
}

// HMAC covers the complete cursor payload, not just a filter fingerprint.
// Bind normalized filters, limit and the ordered key inventory. If objects
// enter/leave/reorder the page, callers restart instead of silently skipping.
func mcpCursorFingerprint(key string, parts ...string) string {
	raw, _ := json.Marshal(parts)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("ops-query-v1\x00"))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}
func mcpSignCursor(key string, p mcpCursorPayload) string {
	raw, _ := json.Marshal(p)
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("ops-cursor-v1\x00"))
	mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func mcpDecodeCursor(key, token, fingerprint string, now time.Time) (int, error) {
	if len(key) < 16 {
		return 0, errors.New("cursor key not configured")
	}
	if token == "" {
		return 0, nil
	}
	if len(token) > 2048 {
		return 0, ErrMCPInvalidArgument
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return 0, ErrMCPInvalidArgument
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return 0, ErrMCPInvalidArgument
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("ops-cursor-v1\x00"))
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return 0, ErrMCPInvalidArgument
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil {
		return 0, ErrMCPInvalidArgument
	}
	var p mcpCursorPayload
	if json.Unmarshal(raw, &p) != nil || p.Fingerprint != fingerprint || p.Offset < 0 || p.Expiry <= now.Unix() {
		return 0, ErrMCPInvalidArgument
	}
	return p.Offset, nil
}
func mcpSlicePage(items []string, limit int, cursor, fingerprint, key string, now time.Time) (Page, error) {
	if len(items) > 10000 {
		return Page{}, errors.New("query exceeds scan bound")
	}
	inventory, _ := json.Marshal(items)
	fp := mcpCursorFingerprint(key, fingerprint, strconv.Itoa(limit), string(inventory))
	offset, err := mcpDecodeCursor(key, cursor, fp, now)
	if err != nil {
		return Page{}, err
	}
	if offset > len(items) {
		return Page{}, ErrMCPInvalidArgument
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	page := Page{Items: items[offset:end], Limit: limit, Total: len(items)}
	if end < len(items) {
		page.NextCursor = mcpSignCursor(key, mcpCursorPayload{Offset: end, Fingerprint: fp, Expiry: now.Add(10 * time.Minute).Unix()})
	}
	return page, nil
}

// ---------------------------------------------------------------------------
// Monitor narrow read interfaces (satisfied by existing stores; fixtures OK)
// ---------------------------------------------------------------------------

// PeopleReader is the read-only slice of SourcesTargetsStore used here.
type PeopleReader interface {
	People() ([]Person, error)
}

// SourceRegistryReader is the read-only slice of SourceRegistry used here.
type SourceRegistryReader interface {
	ListAll(includeArchived bool) []Source
}

// CollectorStateReader is the read-only slice of collectors.StateStore.
type CollectorStateReader interface {
	List() ([]collectors.CollectorState, error)
}

// CollectorArchiveReader is the read-only slice of collectors.ArchiveStore.
type CollectorArchiveReader interface {
	ListPublic() ([]collectors.ArchivePublicRecord, error)
}

// MonitorStores groups the narrow interfaces needed by the monitor readers.
// A fixture can implement only these methods; no write/verify/scrape hook is
// present, so accidental side effects are impossible at compile time.
type MonitorStores struct {
	People    PeopleReader
	Sources   SourceRegistryReader
	State     CollectorStateReader
	Archive   CollectorArchiveReader
	Now       func() time.Time
	CursorKey string
}

func (s MonitorStores) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ---------------------------------------------------------------------------
// Safe DTOs
// ---------------------------------------------------------------------------

// PersonView is a safe person + binding projection. Handles and account IDs
// are never emitted; bindings carry stable IDs and safe display names only.
type PersonView struct {
	Aliases     []string      `json:"aliases,omitempty"`
	PersonAlias string        `json:"person_alias"`
	DisplayName string        `json:"display_name,omitempty"`
	Enabled     bool          `json:"enabled"`
	UpdatedAt   time.Time     `json:"updated_at,omitempty"`
	Bindings    []BindingView `json:"bindings"`
}

type BindingView struct {
	BindingAlias string `json:"binding_alias"`
	SourceAlias  string `json:"source_alias,omitempty"`
	Platform     string `json:"platform,omitempty"`
	AccountAlias string `json:"account_alias,omitempty"`
	Enabled      bool   `json:"enabled"`
	// HasHandle is a boolean only; the handle value itself is not emitted.
	HasHandle    bool   `json:"has_handle"`
	PublicHandle string `json:"public_handle,omitempty"`
	DisplayName  string `json:"display_name,omitempty"`
}

// SourceAccountView is a safe Source Registry projection. target_url /
// status_url / status_path / room_id and raw account_id are deliberately
// excluded — they may carry upstream addresses, credentials or internal paths.
type SourceAccountView struct {
	AccountAlias string    `json:"account_alias,omitempty"`
	RuntimeAlias string    `json:"runtime_alias,omitempty"`
	DisplayName  string    `json:"display_name,omitempty"`
	SourceAlias  string    `json:"source_alias"`
	Platform     string    `json:"platform,omitempty"`
	Enabled      bool      `json:"enabled"`
	State        string    `json:"state,omitempty"`
	Revision     uint64    `json:"revision,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

// CollectorStateView is a safe per-source state projection. Cursor and raw
// error text are excluded; only a classified error code is emitted.
type CollectorStateView struct {
	SourceAlias         string    `json:"source_alias"`
	BaselineReady       bool      `json:"baseline_ready"`
	LastSuccessAt       time.Time `json:"last_success_at,omitempty"`
	NextAllowedAt       time.Time `json:"next_allowed_at,omitempty"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
	SafeErrorCode       string    `json:"safe_error_code,omitempty"`
}

// UpdateView is a safe archived-content projection. Raw URL, author, text and
// media alt text are excluded; platform is a name, account/content are aliases.
type UpdateView struct {
	UpdateAlias  string    `json:"update_alias"`
	Platform     string    `json:"platform,omitempty"`
	AccountAlias string    `json:"account_alias,omitempty"`
	ContentAlias string    `json:"content_alias,omitempty"`
	Kind         string    `json:"kind,omitempty"`
	Status       string    `json:"status,omitempty"`
	PublishedAt  time.Time `json:"published_at,omitempty"`
	TaskID       string    `json:"task_id,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

// AuthHealthView reports only that a credential slot exists and when its file
// metadata changed. It never claims session health.
type AuthHealthView struct {
	SlotAlias       string    `json:"slot_alias"`
	SizeBytes       int64     `json:"size_bytes,omitempty"`
	UpdatedAt       time.Time `json:"updated_at,omitempty"`
	HealthState     string    `json:"health_state"` // always "unknown" here
	MissingEvidence []string  `json:"missing_evidence"`
}

// ---------------------------------------------------------------------------
// Readers
// ---------------------------------------------------------------------------

// MonitorReader produces safe monitor projections from narrow interfaces.
type MonitorReader struct {
	stores MonitorStores
}

func NewMonitorReader(stores MonitorStores) *MonitorReader {
	return &MonitorReader{stores: stores}
}

// ListPeople returns a bounded page of person + binding views.
func (r *MonitorReader) ListPeople(ctx context.Context, platform, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.People == nil {
		return Envelope{}, Page{}, errors.New("people source is not configured")
	}
	people, err := r.stores.People.People()
	if err != nil {
		return Envelope{}, Page{}, err
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform != "" && !mcpKnownPlatform(platform) {
		return Envelope{}, Page{}, ErrMCPInvalidArgument
	}
	views := make([]PersonView, 0, len(people))
	aliases := make([]string, 0, len(people))
	for _, p := range people {
		bindings := make([]BindingView, 0, len(p.Bindings))
		matched := platform == ""
		if len(p.Bindings) > 100 {
			return Envelope{}, Page{}, errors.New("binding set exceeds bound")
		}
		for _, b := range p.Bindings {
			if platform != "" && strings.ToLower(strings.TrimSpace(b.Platform)) == platform {
				matched = true
			}
			if b.SourceID == "" && b.AccountID == "" && b.Platform == "" {
				continue
			}
			bindings = append(bindings, BindingView{
				BindingAlias: mcpAlias(r.stores.CursorKey, "bnd_", b.ID),
				SourceAlias:  mcpAlias(r.stores.CursorKey, "src_", b.SourceID),
				Platform:     mcpPlatform(b.Platform),
				AccountAlias: mcpAlias(r.stores.CursorKey, "acct_", b.AccountID),
				Enabled:      b.Enabled,
				HasHandle:    strings.TrimSpace(b.Handle) != "",
				PublicHandle: mcpPublicHandle(b.Platform, b.Handle), DisplayName: mcpDisplay(b.DisplayName),
			})
		}
		if !matched {
			continue
		}
		view := PersonView{
			PersonAlias: mcpAlias(r.stores.CursorKey, "per_", p.ID),
			DisplayName: mcpDisplay(p.DisplayName),
			Enabled:     p.Enabled,
			Aliases:     mcpDisplayList(p.Aliases),
			UpdatedAt:   p.UpdatedAt,
			Bindings:    bindings,
		}
		views = append(views, view)
		aliases = append(aliases, view.PersonAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].PersonAlias < views[j].PersonAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "people", platform)
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]PersonView, len(views))
	for _, v := range views {
		byAlias[v.PersonAlias] = v
	}
	items := make([]PersonView, 0, len(page.Items.([]string)))
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, nowOr(r.stores.Now), mcpFreshnessFromViews(views, r.stores.now())), page, nil
}

// ListSourceAccounts returns a bounded page of Source Registry projections.
func (r *MonitorReader) ListSourceAccounts(ctx context.Context, platform, state, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.Sources == nil {
		return Envelope{}, Page{}, errors.New("source registry source is not configured")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform != "" && !mcpKnownPlatform(platform) {
		return Envelope{}, Page{}, ErrMCPInvalidArgument
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if platform != "" && !mcpKnownPlatform(platform) {
		return Envelope{}, Page{}, fmt.Errorf("%w: unknown platform", ErrMCPInvalidArgument)
	}
	if state != "" && !mcpKnownSourceState(state) {
		return Envelope{}, Page{}, fmt.Errorf("%w: unknown source state", ErrMCPInvalidArgument)
	}
	sources := r.stores.Sources.ListAll(true)
	views := make([]SourceAccountView, 0, len(sources))
	aliases := make([]string, 0, len(sources))
	for _, s := range sources {
		if platform != "" && strings.ToLower(strings.TrimSpace(s.Platform)) != platform {
			continue
		}
		if state != "" && strings.ToLower(string(s.State)) != state {
			continue
		}
		view := SourceAccountView{
			SourceAlias:  mcpAlias(r.stores.CursorKey, "src_", s.ID),
			AccountAlias: mcpAlias(r.stores.CursorKey, "acct_", s.AccountID),
			RuntimeAlias: mcpAlias(r.stores.CursorKey, "runtime_", nativeSourceKey(s)), DisplayName: mcpDisplay(s.DisplayName),
			Platform:  mcpPlatform(s.Platform),
			Enabled:   s.Enabled,
			State:     mcpEnum(string(s.State), "pending_apply", "pending_credential", "applied", "disabled", "archived"),
			Revision:  s.Revision,
			CreatedAt: s.CreatedAt,
			UpdatedAt: s.UpdatedAt,
		}
		views = append(views, view)
		aliases = append(aliases, view.SourceAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].SourceAlias < views[j].SourceAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "sources", platform, state)
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]SourceAccountView, len(views))
	for _, v := range views {
		byAlias[v.SourceAlias] = v
	}
	items := make([]SourceAccountView, 0, len(page.Items.([]string)))
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, nowOr(r.stores.Now), mcpFreshnessFromSources(views, r.stores.now())), page, nil
}

// ListCollectorStates returns a bounded page of per-source collector states.
func (r *MonitorReader) ListCollectorStates(ctx context.Context, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.State == nil {
		return Envelope{}, Page{}, errors.New("collector state source is not configured")
	}
	states, err := r.stores.State.List()
	if err != nil {
		return Envelope{}, Page{}, err
	}
	views := make([]CollectorStateView, 0, len(states))
	aliases := make([]string, 0, len(states))
	for _, s := range states {
		view := CollectorStateView{
			SourceAlias:         mcpAlias(r.stores.CursorKey, "runtime_", s.SourceKey),
			BaselineReady:       s.BaselineReady,
			LastSuccessAt:       s.LastSuccessAt,
			NextAllowedAt:       s.NextAllowedAt,
			ConsecutiveFailures: s.ConsecutiveFail,
			UpdatedAt:           s.UpdatedAt,
			SafeErrorCode:       mcpClassifyCollectorError(s.LastError),
		}
		views = append(views, view)
		aliases = append(aliases, view.SourceAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].SourceAlias < views[j].SourceAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "collector_state")
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]CollectorStateView, len(views))
	for _, v := range views {
		byAlias[v.SourceAlias] = v
	}
	items := make([]CollectorStateView, 0, len(page.Items.([]string)))
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	now := r.stores.now()
	fresh := MCPFreshUnknown
	for _, v := range views {
		f := mcpFreshness(v.UpdatedAt, now)
		if f == MCPFreshCurrent {
			fresh = MCPFreshCurrent
			break
		}
		if f == MCPFreshStale {
			fresh = MCPFreshStale
		}
	}
	return r.envelope(page, now, fresh), page, nil
}

// ListRecentUpdates returns a bounded page of archived-content projections.
// It never fetches from an upstream platform — it only reads the local archive.
func (r *MonitorReader) ListRecentUpdates(ctx context.Context, platform, status, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.Archive == nil {
		return Envelope{}, Page{}, errors.New("collector archive source is not configured")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform != "" && !mcpKnownPlatform(platform) {
		return Envelope{}, Page{}, ErrMCPInvalidArgument
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && !mcpKnownArchiveStatus(status) {
		return Envelope{}, Page{}, fmt.Errorf("%w: unknown archive status", ErrMCPInvalidArgument)
	}
	records, err := r.stores.Archive.ListPublic()
	if err != nil {
		return Envelope{}, Page{}, err
	}
	views := make([]UpdateView, 0, len(records))
	aliases := make([]string, 0, len(records))
	for _, rec := range records {
		if platform != "" && strings.ToLower(strings.TrimSpace(rec.Source.Platform)) != platform {
			continue
		}
		if status != "" && strings.ToLower(string(rec.Status)) != status {
			continue
		}
		view := UpdateView{
			UpdateAlias:  mcpAlias(r.stores.CursorKey, "upd_", rec.ExternalKey),
			Platform:     mcpPlatform(rec.Source.Platform),
			AccountAlias: mcpAlias(r.stores.CursorKey, "acct_", rec.Source.Account),
			ContentAlias: mcpAlias(r.stores.CursorKey, "content_", rec.Source.ContentID),
			Kind:         mcpEnum(rec.Kind, "post", "story", "reel", "video", "live", "image", "text", "message", "recording", "feed", "short", "album", "photo", "link"),
			Status:       mcpEnum(string(rec.Status), "discovered", "baseline", "task_pending", "task_created", "task_failed", "unrouted", "replay_cached", "legacy_seen", "legacy_completed", "legacy_retryable"),
			PublishedAt:  rec.PublishedAt,
			TaskID:       mcpTaskID(rec.TaskID),
			UpdatedAt:    rec.UpdatedAt,
		}
		views = append(views, view)
		aliases = append(aliases, view.UpdateAlias)
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].UpdatedAt.Equal(views[j].UpdatedAt) {
			return views[i].UpdateAlias < views[j].UpdateAlias
		}
		return views[i].UpdatedAt.After(views[j].UpdatedAt)
	})
	aliases = aliases[:0]
	for _, v := range views {
		aliases = append(aliases, v.UpdateAlias)
	}
	fp := mcpCursorFingerprint(r.stores.CursorKey, "updates", platform, status)
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]UpdateView, len(views))
	for _, v := range views {
		byAlias[v.UpdateAlias] = v
	}
	items := make([]UpdateView, 0, len(page.Items.([]string)))
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, nowOr(r.stores.Now), mcpFreshnessFromUpdates(views, r.stores.now())), page, nil
}

// AuthHealthFromSlots converts already-redacted metadata slots into an
// explicitly-unknown health projection. It accepts no cookie values by type.
func AuthHealthFromSlots(slots []InstagramCookieSlot, now time.Time, key string) []AuthHealthView {
	views := make([]AuthHealthView, 0, len(slots))
	for _, s := range slots {
		views = append(views, AuthHealthView{
			SlotAlias:   mcpAlias(key, "slot_", s.ID),
			SizeBytes:   s.SizeBytes,
			UpdatedAt:   s.UpdatedAt,
			HealthState: "unknown",
			MissingEvidence: []string{
				"cookie_pool_state", "auth_outcome", "expiry", "rate_limit_reason",
			},
		})
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].SlotAlias < views[j].SlotAlias })
	return views
}

func (r *MonitorReader) envelope(data interface{}, now time.Time, fresh MCPFreshness) Envelope {
	return Envelope{APIVersion: "mcp-v1", Data: data, ObservedAt: now, Freshness: fresh}
}

func nowOr(fn func() time.Time) time.Time {
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func mcpKnownPlatform(p string) bool {
	switch p {
	case "x", "instagram", "youtube", "showroom", "streamlink", "melink", "joylink", "tiktok", "tiktoklive":
		return true
	}
	return false
}

func mcpKnownSourceState(s string) bool {
	switch s {
	case "pending_apply", "pending_credential", "applied", "disabled", "archived":
		return true
	}
	return false
}

func mcpKnownArchiveStatus(s string) bool {
	switch s {
	case "discovered", "baseline", "task_pending", "task_created", "task_failed", "unrouted",
		"replay_cached", "legacy_seen", "legacy_completed", "legacy_retryable":
		return true
	}
	return false
}

// mcpClassifyCollectorError maps any raw collector error into a fixed safe
// code. Unknown shapes never leak the raw message.
func mcpClassifyCollectorError(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	switch {
	case s == "story_unconfirmed" || strings.Contains(s, "story_unconfirmed"):
		return "story_unconfirmed"
	case strings.Contains(s, "401"):
		return "http_401"
	case strings.Contains(s, "403"):
		return "http_403"
	case strings.Contains(s, "429"):
		return "http_429"
	case strings.Contains(s, "5"+"00") || strings.Contains(s, "502") || strings.Contains(s, "503"):
		return "http_5xx"
	default:
		return "source_failure"
	}
}

func mcpFreshnessFromViews(views []PersonView, now time.Time) MCPFreshness {
	fresh := MCPFreshUnknown
	for _, v := range views {
		if f := mcpFreshness(v.UpdatedAt, now); f == MCPFreshCurrent {
			return MCPFreshCurrent
		} else if f == MCPFreshStale {
			fresh = MCPFreshStale
		}
	}
	return fresh
}

func mcpFreshnessFromSources(views []SourceAccountView, now time.Time) MCPFreshness {
	fresh := MCPFreshUnknown
	for _, v := range views {
		if f := mcpFreshness(v.UpdatedAt, now); f == MCPFreshCurrent {
			return MCPFreshCurrent
		} else if f == MCPFreshStale {
			fresh = MCPFreshStale
		}
	}
	return fresh
}

func mcpFreshnessFromUpdates(views []UpdateView, now time.Time) MCPFreshness {
	fresh := MCPFreshUnknown
	for _, v := range views {
		if f := mcpFreshness(v.UpdatedAt, now); f == MCPFreshCurrent {
			return MCPFreshCurrent
		} else if f == MCPFreshStale {
			fresh = MCPFreshStale
		}
	}
	return fresh
}

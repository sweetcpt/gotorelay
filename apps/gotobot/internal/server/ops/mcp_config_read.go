package ops

import (
	"context"
	"gotobot/internal/scheduler/tasks"
	"sort"
	"strconv"
	"time"
)

type MCPAccountView struct {
	AccountAlias      string    `json:"account_alias"`
	Platform          string    `json:"platform"`
	DisplayName       string    `json:"display_name,omitempty"`
	Purpose           string    `json:"purpose"`
	Enabled           bool      `json:"enabled"`
	Status            string    `json:"status"`
	CredentialPresent bool      `json:"credential_present"`
	CooldownUntil     time.Time `json:"cooldown_until,omitempty"`
	SafeErrorCode     string    `json:"safe_error_code,omitempty"`
	UpdatedAt         time.Time `json:"updated_at"`
	Y2APresent        *bool     `json:"y2a_present,omitempty"`
	Y2AFormatOK       *bool     `json:"y2a_format_ok,omitempty"`
}

func (s *MCPReadService) Accounts(ctx context.Context, limit int, cursor string) (MCPPage[MCPAccountView], error) {
	if s.d.accounts == nil {
		return MCPPage[MCPAccountView]{}, errMCPUnavailable
	}
	items := []MCPAccountView{}
	keys := []string{}
	for _, a := range s.d.accounts.Accounts() {
		if ctx.Err() != nil {
			return MCPPage[MCPAccountView]{}, ctx.Err()
		}
		v := MCPAccountView{AccountAlias: s.alias("acct_", a.ID), Platform: mcpPlatform(string(a.Platform)), DisplayName: mcpDisplay(a.DisplayName), Purpose: mcpEnum(string(a.Purpose), "download", "upload", "both"), Enabled: a.Enabled, Status: mcpEnum(string(a.Status), "ready", "unavailable", "cooling_down", "disabled", "needs_login", "failed"), CredentialPresent: a.CredentialPresent, CooldownUntil: a.CooldownUntil, SafeErrorCode: mcpClassifyCollectorError(a.LastFailure), UpdatedAt: a.UpdatedAt}
		if s.d.y2a != nil && (a.Platform == PlatformBilibili || a.Platform == PlatformAcfun) && (a.Purpose == AccountPurposeUpload || a.Purpose == AccountPurposeBoth) && y2aAccountPattern.MatchString(a.ID) {
			present, valid := s.d.y2a.localCookieStatus(string(a.Platform), a.ID)
			v.Y2APresent = &present
			v.Y2AFormatOK = &valid
		}
		items = append(items, v)
		keys = append(keys, v.AccountAlias)
	}
	return domainPage(s, "accounts", items, keys, limit, cursor)
}

type MCPTargetView struct {
	TargetAlias   string    `json:"target_alias"`
	DisplayName   string    `json:"display_name,omitempty"`
	Platform      string    `json:"platform"`
	Kind          string    `json:"kind,omitempty"`
	Enabled       bool      `json:"enabled"`
	Verification  string    `json:"verification,omitempty"`
	VerifiedAt    time.Time `json:"verified_at,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
	AdminAlert    bool      `json:"admin_alert"`
	SafeErrorCode string    `json:"safe_error_code,omitempty"`
	Store         string    `json:"store"`
}

func (s *MCPReadService) Targets(ctx context.Context, limit int, cursor string) (MCPPage[MCPTargetView], error) {
	if s.d.accounts == nil && s.d.manager == nil {
		return MCPPage[MCPTargetView]{}, errMCPUnavailable
	}
	items := []MCPTargetView{}
	keys := []string{}
	if s.d.accounts != nil {
		for _, a := range s.d.accounts.TelegramTargets() {
			v := MCPTargetView{TargetAlias: s.alias("tgt_", a.ID), DisplayName: mcpDisplay(a.DisplayName), Platform: "telegram", Enabled: a.Enabled, Verification: mcpEnum(string(a.Verification), "pending_verification", "verified", "failed"), VerifiedAt: a.VerifiedAt, UpdatedAt: a.UpdatedAt, AdminAlert: a.AdminAlert, SafeErrorCode: mcpClassifyCollectorError(a.LastFailure), Store: "account_store"}
			items = append(items, v)
			keys = append(keys, "account:"+v.TargetAlias)
		}
	}
	if s.d.manager != nil {
		for _, a := range s.d.manager.Targets() {
			v := MCPTargetView{TargetAlias: s.alias("tgt_", a.ID), DisplayName: mcpDisplay(a.DisplayName), Platform: "telegram", Enabled: a.Enabled, Kind: mcpEnum(string(a.Kind), "peer_user", "peer_chat", "peer_channel", "peer_self"), Store: "legacy_manager"}
			items = append(items, v)
			keys = append(keys, "legacy:"+v.TargetAlias)
		}
	}
	if ctx.Err() != nil {
		return MCPPage[MCPTargetView]{}, ctx.Err()
	}
	return domainPage(s, "targets", items, keys, limit, cursor)
}

type MCPFailureView struct {
	FailureAlias       string    `json:"failure_alias"`
	SourceAlias        string    `json:"source_alias"`
	Platform           string    `json:"platform"`
	AccountAlias       string    `json:"account_alias"`
	AccountDisplayName string    `json:"account_display_name,omitempty"`
	Stage              string    `json:"stage"`
	ErrorCode          string    `json:"error_code"`
	NotificationStatus string    `json:"notification_status"`
	OccurredAt         time.Time `json:"occurred_at"`
	Current            bool      `json:"current"`
	ResolvedAt         time.Time `json:"resolved_at,omitempty"`
}

func (s *MCPReadService) Failures(ctx context.Context, limit int, cursor string) (MCPPage[MCPFailureView], error) {
	return s.ScopedFailures(ctx, limit, cursor, true)
}

func (s *MCPReadService) ScopedFailures(ctx context.Context, limit int, cursor string, includeLedger bool) (MCPPage[MCPFailureView], error) {
	if s.d.accounts == nil && (!includeLedger || s.d.ledger == nil) {
		return MCPPage[MCPFailureView]{}, errMCPUnavailable
	}
	items := []MCPFailureView{}
	keys := []string{}
	if s.d.accounts != nil {
		for i, a := range s.d.accounts.Failures() {
			v := MCPFailureView{FailureAlias: s.alias("failure_", a.ID), SourceAlias: s.alias("acct_", a.RoomKey), Platform: mcpPlatform(string(a.Platform)), AccountAlias: s.alias("acct_", a.AccountID), AccountDisplayName: mcpDisplay(a.AccountDisplayName), Stage: mcpEnum(a.Stage, "upload", "download", "delivery", "verify", "login", "submit", "publish", "telegram", "bilibili", "acfun"), ErrorCode: mcpClassifyCollectorError(a.ErrorCode), NotificationStatus: mcpEnum(a.NotificationStatus, "pending", "sent", "failed", "skipped", "done", "not_configured"), OccurredAt: a.OccurredAt, Current: a.Current, ResolvedAt: a.ResolvedAt}
			items = append(items, v)
			keys = append(keys, v.FailureAlias+":"+strconv.Itoa(i))
		}
	}
	if includeLedger && s.d.ledger != nil {
		type ledgerFailure struct {
			view            MCPFailureView
			recordID        string
			recordUpdatedAt time.Time
		}
		var failures []ledgerFailure
		err := s.d.ledger.WalkRecords(ctx, func(r tasks.Record) bool {
			if r.AlertAcknowledged {
				return true
			}
			add := func(index int, stage, platform, code string, at time.Time) {
				alias := s.alias("failure_", "ledger|"+r.ID+"|"+strconv.Itoa(index))
				if at.IsZero() {
					at = r.UpdatedAt
				}
				view := MCPFailureView{FailureAlias: alias, SourceAlias: s.alias("task_", r.ID), Platform: mcpPlatform(platform), Stage: stage, ErrorCode: code, NotificationStatus: "unknown", OccurredAt: at, Current: true}
				failures = append(failures, ledgerFailure{view: view, recordID: r.ID, recordUpdatedAt: r.UpdatedAt})
			}
			before := len(failures)
			for i, d := range r.Deliveries {
				switch d.Status {
				case tasks.DeliveryFailed:
					add(i, "delivery", string(d.Platform), "delivery_failed", d.UpdatedAt)
				case tasks.DeliveryUncertain:
					add(i, "delivery", string(d.Platform), "delivery_uncertain", d.UpdatedAt)
				}
			}
			if len(failures) == before && r.Status == tasks.StatusFailed {
				add(-1, "task", "", "task_failed", r.UpdatedAt)
			}
			return true
		})
		if err != nil {
			return MCPPage[MCPFailureView]{}, err
		}
		sort.SliceStable(failures, func(i, j int) bool {
			if failures[i].recordUpdatedAt.Equal(failures[j].recordUpdatedAt) {
				return failures[i].recordID < failures[j].recordID
			}
			return failures[i].recordUpdatedAt.After(failures[j].recordUpdatedAt)
		})
		for _, failure := range failures {
			items = append(items, failure.view)
			keys = append(keys, failure.view.FailureAlias)
		}
	}
	if ctx.Err() != nil {
		return MCPPage[MCPFailureView]{}, ctx.Err()
	}
	return domainPage(s, "failures", items, keys, limit, cursor)
}

type MCPDeliveryRuleView struct {
	SourceAlias          string    `json:"source_alias"`
	SourcePlatform       string    `json:"source_platform"`
	PersonAlias          string    `json:"person_alias,omitempty"`
	SourceDisplayName    string    `json:"source_display_name,omitempty"`
	TelegramEnabled      bool      `json:"telegram_enabled"`
	TelegramTargets      []string  `json:"telegram_targets"`
	BilibiliEnabled      bool      `json:"bilibili_enabled"`
	BilibiliAccountAlias string    `json:"bilibili_account_alias,omitempty"`
	AcfunEnabled         bool      `json:"acfun_enabled"`
	AcfunAccountAlias    string    `json:"acfun_account_alias,omitempty"`
	HasTitleTemplate     bool      `json:"has_title_template"`
	HasDescription       bool      `json:"has_description"`
	Tags                 []string  `json:"tags"`
	Version              int       `json:"version"`
	UpdatedAt            time.Time `json:"updated_at"`
}

func (s *MCPReadService) DeliveryRules(ctx context.Context, limit int, cursor string) (MCPPage[MCPDeliveryRuleView], error) {
	if s.d.accounts == nil {
		return MCPPage[MCPDeliveryRuleView]{}, errMCPUnavailable
	}
	items := []MCPDeliveryRuleView{}
	keys := []string{}
	for _, a := range s.d.accounts.RoomRules() {
		if e := boundNested(len(a.TelegramTargetIDs)); e != nil {
			return MCPPage[MCPDeliveryRuleView]{}, e
		}
		v := MCPDeliveryRuleView{SourceAlias: s.alias("acct_", a.RoomKey), SourcePlatform: mcpPlatform(string(a.SourcePlatform)), PersonAlias: s.alias("per_", a.PersonID), SourceDisplayName: mcpDisplay(a.SourceDisplayName), TelegramEnabled: a.TelegramEnabled, TelegramTargets: s.aliases("tgt_", a.TelegramTargetIDs), BilibiliEnabled: a.BilibiliEnabled, BilibiliAccountAlias: s.alias("acct_", a.BilibiliAccountID), AcfunEnabled: a.AcfunEnabled, AcfunAccountAlias: s.alias("acct_", a.AcfunAccountID), HasTitleTemplate: a.TitleTemplate != "", HasDescription: a.Description != "", Tags: mcpDisplayList(a.Tags), Version: a.Version, UpdatedAt: a.UpdatedAt}
		items = append(items, v)
		keys = append(keys, v.SourcePlatform+":"+v.SourceAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPDeliveryRuleView]{}, ctx.Err()
	}
	return domainPage(s, "delivery-rules", items, keys, limit, cursor)
}

type MCPRouteDestination struct {
	TargetAlias string `json:"target_alias"`
	Required    bool   `json:"required"`
}
type MCPRouteView struct {
	RouteAlias   string                `json:"route_alias"`
	Name         string                `json:"name,omitempty"`
	Priority     int                   `json:"priority"`
	Enabled      bool                  `json:"enabled"`
	Site         string                `json:"site,omitempty"`
	AccountAlias string                `json:"account_alias,omitempty"`
	ContentAlias string                `json:"content_alias,omitempty"`
	Destinations []MCPRouteDestination `json:"destinations"`
}

func (s *MCPReadService) Routes(ctx context.Context, limit int, cursor string) (MCPPage[MCPRouteView], error) {
	if s.d.manager == nil {
		return MCPPage[MCPRouteView]{}, errMCPUnavailable
	}
	items := []MCPRouteView{}
	keys := []string{}
	for _, a := range s.d.manager.Routes() {
		if e := boundNested(len(a.Destinations)); e != nil {
			return MCPPage[MCPRouteView]{}, e
		}
		v := MCPRouteView{RouteAlias: s.alias("route_", a.ID), Name: mcpDisplay(a.Name), Priority: a.Priority, Enabled: a.Enabled, Site: mcpPlatform(a.Match.Site), AccountAlias: s.alias("acct_", a.Match.Account), ContentAlias: s.alias("content_", a.Match.ContentID), Destinations: []MCPRouteDestination{}}
		for _, dest := range a.Destinations {
			v.Destinations = append(v.Destinations, MCPRouteDestination{TargetAlias: s.alias("tgt_", dest.TargetID), Required: dest.Required})
		}
		items = append(items, v)
		keys = append(keys, v.RouteAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPRouteView]{}, ctx.Err()
	}
	return domainPage(s, "routes", items, keys, limit, cursor)
}

type MCPRoutePreview struct {
	Matched      bool                  `json:"matched"`
	Fallback     bool                  `json:"fallback"`
	RuleAlias    string                `json:"rule_alias,omitempty"`
	RuleName     string                `json:"rule_name,omitempty"`
	Destinations []MCPRouteDestination `json:"destinations"`
}

func (s *MCPReadService) Preview(ctx context.Context, alias string) (MCPRoutePreview, error) {
	if s.d.manager == nil || s.d.sourceRegistry == nil {
		return MCPRoutePreview{}, errMCPUnavailable
	}
	// Pure route computation for a preexisting, server-owned source.
	for _, a := range s.d.sourceRegistry.ListAll(true) {
		if s.alias("src_", a.ID) != alias {
			continue
		}
		p, e := s.d.manager.Preview(tasks.RouteSource{Site: a.Platform, Account: a.AccountID})
		if e != nil {
			return MCPRoutePreview{}, e
		}
		if e = boundNested(len(p.Deliveries)); e != nil {
			return MCPRoutePreview{}, e
		}
		v := MCPRoutePreview{Matched: p.Matched, Fallback: p.Fallback, RuleAlias: s.alias("route_", p.RuleID), RuleName: mcpDisplay(p.RuleName), Destinations: []MCPRouteDestination{}}
		for _, dest := range p.Deliveries {
			v.Destinations = append(v.Destinations, MCPRouteDestination{TargetAlias: s.alias("tgt_", dest.TargetID), Required: dest.Required})
		}
		return v, ctx.Err()
	}
	return MCPRoutePreview{}, ErrMCPMissing
}

type MCPNotificationView struct {
	RuleAlias  string    `json:"rule_alias"`
	Name       string    `json:"name,omitempty"`
	Enabled    bool      `json:"enabled"`
	EventTypes []string  `json:"event_types"`
	Targets    []string  `json:"targets"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (s *MCPReadService) Notifications(ctx context.Context, limit int, cursor string) (MCPPage[MCPNotificationView], error) {
	if s.d.accounts == nil {
		return MCPPage[MCPNotificationView]{}, errMCPUnavailable
	}
	items := []MCPNotificationView{}
	keys := []string{}
	for _, a := range s.d.accounts.NotificationRules() {
		if e := boundNested(len(a.TargetIDs)); e != nil {
			return MCPPage[MCPNotificationView]{}, e
		}
		v := MCPNotificationView{RuleAlias: s.alias("notify_", a.ID), Name: mcpDisplay(a.Name), Enabled: a.Enabled, EventTypes: mcpDisplayList(a.EventTypes), Targets: s.aliases("tgt_", a.TargetIDs), UpdatedAt: a.UpdatedAt}
		items = append(items, v)
		keys = append(keys, v.RuleAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPNotificationView]{}, ctx.Err()
	}
	return domainPage(s, "notifications", items, keys, limit, cursor)
}

type MCPIntegrationView struct {
	Platform              string    `json:"platform"`
	Enabled               bool      `json:"enabled"`
	ConfigurationReadable bool      `json:"configuration_readable"`
	PersistedBy           string    `json:"persisted_by"`
	EnforcedBy            string    `json:"enforced_by"`
	UpdatedAt             time.Time `json:"updated_at,omitempty"`
}

func (s *MCPReadService) Integrations(ctx context.Context, limit int, cursor string) (MCPPage[MCPIntegrationView], error) {
	if s.d.accounts == nil {
		return MCPPage[MCPIntegrationView]{}, errMCPUnavailable
	}
	items := []MCPIntegrationView{}
	keys := []string{}
	for _, a := range s.d.integrationViews() {
		v := MCPIntegrationView{Platform: mcpPlatform(string(a.Platform)), Enabled: a.Enabled, ConfigurationReadable: a.Writable, PersistedBy: a.PersistedBy, EnforcedBy: a.EnforcedBy, UpdatedAt: a.UpdatedAt}
		items = append(items, v)
		keys = append(keys, v.Platform)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPIntegrationView]{}, ctx.Err()
	}
	return domainPage(s, "integrations", items, keys, limit, cursor)
}

type MCPP3AccountView struct {
	AccountAlias string    `json:"account_alias"`
	DisplayName  string    `json:"display_name,omitempty"`
	Enabled      bool      `json:"enabled"`
	Status       string    `json:"status"`
	QRExpiresAt  time.Time `json:"qr_expires_at,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (s *MCPReadService) P3Accounts(ctx context.Context, limit int, cursor string) (MCPPage[MCPP3AccountView], error) {
	if s.d.p3 == nil {
		return MCPPage[MCPP3AccountView]{}, errMCPUnavailable
	}
	items := []MCPP3AccountView{}
	keys := []string{}
	for _, a := range s.d.p3.Accounts() {
		v := MCPP3AccountView{AccountAlias: s.alias("acct_", a.ID), DisplayName: mcpDisplay(a.DisplayName), Enabled: a.Enabled, Status: mcpEnum(string(a.Status), "unconfigured", "pending", "active", "expired", "disabled", "waiting", "qr_pending"), QRExpiresAt: a.QRExpiresAt, UpdatedAt: a.UpdatedAt}
		items = append(items, v)
		keys = append(keys, v.AccountAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPP3AccountView]{}, ctx.Err()
	}
	return domainPage(s, "p3-accounts", items, keys, limit, cursor)
}

type MCPP3RouteView struct {
	Level            string   `json:"level"`
	ScopeAlias       string   `json:"scope_alias,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	HasTitleTemplate bool     `json:"has_title_template"`
	HasDescription   bool     `json:"has_description"`
	Tags             []string `json:"tags"`
	Partition        int      `json:"partition"`
	Copyright        int      `json:"copyright"`
	BilibiliAccounts []string `json:"bilibili_accounts"`
	TelegramRequired bool     `json:"telegram_required"`
	BilibiliEnabled  bool     `json:"bilibili_enabled"`
}

func (s *MCPReadService) P3Routes(ctx context.Context, limit int, cursor string) (MCPPage[MCPP3RouteView], error) {
	if s.d.p3 == nil {
		return MCPPage[MCPP3RouteView]{}, errMCPUnavailable
	}
	a := s.d.p3.Snapshot()
	items := []MCPP3RouteView{}
	keys := []string{}
	add := func(level, id string, r P3RouteConfig) error {
		if e := boundNested(len(r.BilibiliAccounts)); e != nil {
			return e
		}
		v := MCPP3RouteView{Level: level, ScopeAlias: s.alias("acct_", id), Mode: mcpEnum(r.Mode, "serial", "parallel"), HasTitleTemplate: r.TitleTemplate != "", HasDescription: r.Description != "", Tags: mcpDisplayList(r.Tags), Partition: r.Partition, Copyright: r.Copyright, BilibiliAccounts: s.aliases("acct_", r.BilibiliAccounts), TelegramRequired: r.TelegramRequired, BilibiliEnabled: r.BilibiliEnabled}
		items = append(items, v)
		keys = append(keys, level+":"+v.ScopeAlias)
		return nil
	}
	if e := add("global", "", a.Global); e != nil {
		return MCPPage[MCPP3RouteView]{}, e
	}
	for _, m := range []struct {
		level string
		rows  map[string]P3RouteConfig
	}{{"group", a.Groups}, {"room", a.Rooms}} {
		ids := []string{}
		for id := range m.rows {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if e := add(m.level, id, m.rows[id]); e != nil {
				return MCPPage[MCPP3RouteView]{}, e
			}
		}
	}
	if ctx.Err() != nil {
		return MCPPage[MCPP3RouteView]{}, ctx.Err()
	}
	return domainPage(s, "p3-routes", items, keys, limit, cursor)
}

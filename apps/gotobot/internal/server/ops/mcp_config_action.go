package ops

import (
	"gotobot/internal/media"

	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/server/mcpaction"
	"gotobot/internal/scheduler/tasks"
)

type configMutation func() (mcpaction.Outcome, error)

func (s *MCPReadService) configRevision(values ...any) string {
	b, _ := json.Marshal(values)
	h := hmac.New(sha256.New, []byte(s.key))
	h.Write([]byte("mcp-config-revision-v1\x00"))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func cfgChange(field string, before, after any) mcpaction.Change {
	return mcpaction.Change{Field: field, Before: fmt.Sprint(before), After: fmt.Sprint(after)}
}
func cfgApplied(object, evidence string, applied bool) mcpaction.Outcome {
	return mcpaction.Outcome{State: "succeeded", Object: object, Evidence: evidence, Applied: &applied}
}
func cfgTarget(alias, platform, name string, required bool) mcpaction.Target {
	return mcpaction.Target{Alias: alias, Platform: platform, DisplayName: mcpDisplay(name), Required: required}
}
func cfgUniqueTargets(values []mcpaction.Target) []mcpaction.Target {
	byID := map[string]mcpaction.Target{}
	for _, t := range values {
		if old, ok := byID[t.Alias]; ok {
			t.Required = t.Required || old.Required
		}
		byID[t.Alias] = t
	}
	out := make([]mcpaction.Target, 0, len(byID))
	for _, t := range byID {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	return out
}
func (s *MCPReadService) ConfigActionSupported(action string) bool {
	if s == nil || s.d == nil {
		return false
	}
	switch action {
	case "set_target_enabled", "set_account_enabled", "set_notification_rule", "set_delivery_rule", "set_integration_enabled":
		return s.d.accounts != nil
	case "create_route", "update_route":
		return s.d.manager != nil
	case "add_recorder_room", "probe_showroom":
		return s.d.showroomBilibili != nil
	case "update_streamlink_target", "set_streamlink_settings", "probe_streamlink":
		return s.d.streamlink != nil
	case "verify_account":
		return s.d.accounts != nil && s.d.y2a != nil && (s.d.mcpAccountProbe != nil || (s.d.y2a.PythonPath != "" && s.d.y2a.BridgePath != ""))
	case "set_upload_priority":
		return s.d.mcpPriorityPath != ""
	default:
		return false
	}
}
func (s *MCPReadService) PreviewConfigAction(ctx context.Context, r mcpaction.Request) (mcpaction.Plan, error) {
	p, _, unlock, e := s.configPlan(ctx, r, "preview")
	if unlock != nil {
		unlock()
	}
	return p, e
}
func (s *MCPReadService) ApplyConfigAction(ctx context.Context, r mcpaction.Request, expected mcpaction.Plan, id string) (mcpaction.Outcome, error) {
	p, apply, unlock, e := s.configPlan(ctx, r, id)
	if unlock != nil {
		defer unlock()
	}
	if e != nil {
		return mcpaction.Outcome{}, e
	}
	if p.Revision != expected.Revision || !reflect.DeepEqual(p.Changes, expected.Changes) || !reflect.DeepEqual(p.Targets, expected.Targets) || p.Effect != expected.Effect {
		return mcpaction.Outcome{}, mcpaction.ErrConflict
	}
	if ctx.Err() != nil {
		return mcpaction.Outcome{}, ctx.Err()
	}
	return apply()
}
func (s *MCPReadService) configPlan(ctx context.Context, r mcpaction.Request, id string) (mcpaction.Plan, configMutation, func(), error) {
	p := mcpaction.Plan{Action: r.Action, Object: r.Object, Changes: []mcpaction.Change{}, Targets: []mcpaction.Target{}, Effect: "save verified configuration; does not start tasks or confirm remote delivery"}
	fail := func(e error) (mcpaction.Plan, configMutation, func(), error) { return p, nil, nil, e }
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	if e := mcpaction.ValidateRequest(r); e != nil {
		return fail(e)
	}
	if !s.ConfigActionSupported(r.Action) {
		return fail(mcpaction.ErrUnsupported)
	}
	switch r.Action {
	case "create_route", "update_route":
		m := s.d.manager
		m.mu.Lock()
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) { m.mu.Unlock(); return fail(e) }
		if m.routesPath == "" {
			return bad(mcpaction.ErrUnavailable)
		}
		var old RouteRule
		var found bool
		newRule := r.Action == "create_route"
		if newRule {
			if r.Object != "new:route" || r.Name == "" || r.Number == nil || r.Enabled == nil || r.Platform == "" || r.Targets == nil || r.Required == nil {
				return bad(mcpaction.ErrInvalid)
			}
		} else {
			for _, v := range m.routes {
				if s.alias("route_", v.ID) == r.Object {
					old = cloneRule(v)
					found = true
					break
				}
			}
			if !found {
				return bad(mcpaction.ErrMissing)
			}
		}
		// Existing rule match selectors are never widened through this interface.
		// New routes explicitly match a supported source platform, with no implicit wildcard.
		if r.Related != "" {
			return bad(mcpaction.ErrInvalid)
		}
		next := cloneRule(old)
		if newRule {
			next.ID = "mcp-" + id
			switch r.Platform {
			case "x", "instagram", "youtube", "showroom", "streamlink", "melink", "joylink", "tiktok", "tiktoklive":
				next.Match.Site = r.Platform
			default:
				return bad(mcpaction.ErrInvalid)
			}
			p.Changes = append(p.Changes, cfgChange("match_site", "absent", next.Match.Site))
		} else if r.Platform != "" && r.Platform != old.Match.Site {
			return bad(mcpaction.ErrInvalid)
		}
		if r.Name != "" {
			next.Name = r.Name
			p.Changes = append(p.Changes, cfgChange("name", mcpDisplay(old.Name), next.Name))
		}
		if r.Enabled != nil {
			next.Enabled = *r.Enabled
			p.Changes = append(p.Changes, cfgChange("enabled", old.Enabled, next.Enabled))
		}
		if r.Number != nil {
			next.Priority = *r.Number
			p.Changes = append(p.Changes, cfgChange("priority", old.Priority, next.Priority))
		}
		if r.Targets != nil {
			if len(r.Targets) == 0 || r.Required == nil {
				return bad(mcpaction.ErrInvalid)
			}
			next.Destinations = nil
			for _, alias := range r.Targets {
				hit := false
				for _, t := range m.targets {
					if s.alias("tgt_", t.ID) == alias {
						if !t.Enabled && next.Enabled {
							return bad(mcpaction.ErrBlocked)
						}
						next.Destinations = append(next.Destinations, RouteDestination{TargetID: t.ID, Required: *r.Required})
						hit = true
						break
					}
				}
				if !hit {
					return bad(mcpaction.ErrMissing)
				}
			}
		} else if r.Required != nil {
			return bad(mcpaction.ErrInvalid)
		}
		oldAliases, newAliases := []string{}, []string{}
		for _, pair := range []struct {
			rule RouteRule
			dest *[]string
		}{{old, &oldAliases}, {next, &newAliases}} {
			for _, v := range pair.rule.Destinations {
				t, ok := m.targets[v.TargetID]
				if !ok {
					return bad(mcpaction.ErrMissing)
				}
				alias := s.alias("tgt_", t.ID)
				*pair.dest = append(*pair.dest, alias+":"+strconv.FormatBool(v.Required))
				p.Targets = append(p.Targets, cfgTarget(alias, "telegram", t.DisplayName, v.Required))
			}
		}
		if r.Targets != nil {
			p.Changes = append(p.Changes, cfgChange("destinations", strings.Join(oldAliases, ","), strings.Join(newAliases, ",")))
		}
		if len(p.Changes) == 0 {
			return bad(mcpaction.ErrInvalid)
		}
		normalized, e := normalizeRule(next, m.targets, m.routes, old.ID)
		if e != nil {
			return bad(mcpaction.ErrInvalid)
		}
		p.Targets = cfgUniqueTargets(p.Targets)
		p.Revision = s.configRevision(r.Action, m.routeAuthority, m.routes, m.targets)
		p.Effect = "save legacy route for future tasks; frozen tasks unchanged; authority may prefer account rules"
		return p, func() (mcpaction.Outcome, error) {
			var v RouteRule
			var e error
			if newRule {
				v, e = m.createRouteLocked(normalized)
			} else {
				v, e = m.updateRouteLocked(old.ID, normalized)
			}
			if e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			if got, ok := m.routes[v.ID]; !ok || !reflect.DeepEqual(got, v) {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			return cfgApplied(s.alias("route_", v.ID), "manager_route_saved", false), nil
		}, m.mu.Unlock, nil

	case "set_target_enabled", "set_account_enabled", "set_notification_rule", "set_delivery_rule", "set_integration_enabled":
		a := s.d.accounts
		var selected *Source
		unlockSource := func() {}
		if r.Action == "set_delivery_rule" && strings.HasPrefix(r.Object, "src_") {
			registry := s.d.sourceRegistry
			if registry == nil {
				return fail(mcpaction.ErrUnavailable)
			}
			registry.mu.RLock()
			unlockSource = registry.mu.RUnlock
			for _, v := range registry.sources {
				if s.alias("src_", v.ID) == r.Object && v.State != SourceStateArchived && r.Platform == v.Platform {
					copy := v
					selected = &copy
					break
				}
			}
			if selected == nil {
				unlockSource()
				return fail(mcpaction.ErrMissing)
			}
		}
		a.mu.Lock()
		unlock := func() { a.mu.Unlock(); unlockSource() }
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) { unlock(); return fail(e) }
		if a.path == "" {
			return bad(mcpaction.ErrUnavailable)
		}
		// Hold the existing AccountStore lock until compare-and-save completes.
		// The revision includes referenced targets, account status and gate changes.
		p.Revision = s.configRevision(r.Action, selected, a.data.Accounts, a.data.TelegramTargets, a.data.RoomRules, a.data.NotificationRules, a.data.Integrations)
		findTarget := func(alias string) (TelegramTarget, bool) {
			for _, v := range a.data.TelegramTargets {
				if s.alias("tgt_", v.ID) == alias {
					return v, true
				}
			}
			return TelegramTarget{}, false
		}
		findAccount := func(alias string) (storedAccount, bool) {
			for _, v := range a.data.Accounts {
				if s.alias("acct_", v.ID) == alias {
					return v, true
				}
			}
			return storedAccount{}, false
		}
		appendTarget := func(raw string, required bool) error {
			t, ok := a.data.TelegramTargets[raw]
			if !ok {
				return mcpaction.ErrMissing
			}
			p.Targets = append(p.Targets, cfgTarget(s.alias("tgt_", t.ID), "telegram", t.DisplayName, required))
			return nil
		}
		appendAccount := func(raw string, required bool) error {
			if raw == "" {
				return nil
			}
			t, ok := a.data.Accounts[raw]
			if !ok {
				return mcpaction.ErrMissing
			}
			p.Targets = append(p.Targets, cfgTarget(s.alias("acct_", t.ID), string(t.Platform), t.DisplayName, required))
			return nil
		}
		targetIDs := func(aliases []string) ([]string, error) {
			ids := []string{}
			for _, alias := range aliases {
				v, ok := findTarget(alias)
				if !ok {
					return nil, mcpaction.ErrMissing
				}
				ids = append(ids, v.ID)
			}
			return ids, nil
		}
		var run configMutation
		switch r.Action {
		case "set_target_enabled":
			if r.Enabled == nil {
				return bad(mcpaction.ErrInvalid)
			}
			old, ok := findTarget(r.Object)
			if !ok {
				return bad(mcpaction.ErrMissing)
			}
			if *r.Enabled && old.Verification != TargetVerified {
				return bad(mcpaction.ErrBlocked)
			}
			p.Changes = append(p.Changes, cfgChange("enabled", old.Enabled, *r.Enabled))
			p.Targets = append(p.Targets, cfgTarget(r.Object, "telegram", old.DisplayName, false))
			p.Effect = "save AccountStore target gate; legacy route targets and frozen deliveries unchanged"
			run = func() (mcpaction.Outcome, error) {
				v, e := a.setTelegramTargetEnabledLocked(old.ID, *r.Enabled)
				if e != nil || v.Enabled != *r.Enabled {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(r.Object, "account_store_target_saved", false), nil
			}
		case "set_account_enabled":
			if r.Enabled == nil {
				return bad(mcpaction.ErrInvalid)
			}
			old, ok := findAccount(r.Object)
			if !ok {
				return bad(mcpaction.ErrMissing)
			}
			// Never reset status/cooldown/failure streak or alter credentials.
			next := safeAccount(old)
			next.Enabled = *r.Enabled
			p.Changes = append(p.Changes, cfgChange("enabled", old.Enabled, next.Enabled))
			p.Targets = append(p.Targets, cfgTarget(r.Object, string(old.Platform), old.DisplayName, false))
			p.Effect = "save account enabled flag; existing cooldown and verification status retained"
			run = func() (mcpaction.Outcome, error) {
				if e := a.upsertAccountLocked(next); e != nil || a.data.Accounts[old.ID].Enabled != next.Enabled {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(r.Object, "account_enabled_saved", false), nil
			}
		case "set_notification_rule":
			var old NotificationRule
			found := false
			isNew := r.Object == "new:notification_rule"
			if !isNew {
				for _, v := range a.data.NotificationRules {
					if s.alias("notify_", v.ID) == r.Object {
						old = v
						found = true
						break
					}
				}
				if !found {
					return bad(mcpaction.ErrMissing)
				}
			}
			next := old
			if isNew {
				next.ID = "mcp-" + id
				if r.Name == "" || r.Enabled == nil || len(r.Values) == 0 || len(r.Targets) == 0 {
					return bad(mcpaction.ErrInvalid)
				}
			}
			if r.Name != "" {
				next.Name = r.Name
				p.Changes = append(p.Changes, cfgChange("name", mcpDisplay(old.Name), next.Name))
			}
			if r.Enabled != nil {
				next.Enabled = *r.Enabled
				p.Changes = append(p.Changes, cfgChange("enabled", old.Enabled, next.Enabled))
			}
			if r.Values != nil {
				next.EventTypes = append([]string{}, r.Values...)
				for _, v := range next.EventTypes {
					if !safeNotificationEvent(v) {
						return bad(mcpaction.ErrInvalid)
					}
				}
				p.Changes = append(p.Changes, cfgChange("event_types", strings.Join(old.EventTypes, ","), strings.Join(next.EventTypes, ",")))
			}
			if r.Targets != nil {
				var e error
				next.TargetIDs, e = targetIDs(r.Targets)
				if e != nil {
					return bad(e)
				}
				p.Changes = append(p.Changes, cfgChange("targets", strings.Join(s.aliases("tgt_", old.TargetIDs), ","), strings.Join(r.Targets, ",")))
			}
			if len(next.TargetIDs) == 0 || len(next.EventTypes) == 0 || len(p.Changes) == 0 {
				return bad(mcpaction.ErrInvalid)
			}
			for _, t := range append(append([]string{}, old.TargetIDs...), next.TargetIDs...) {
				if e := appendTarget(t, true); e != nil {
					return bad(e)
				}
			}
			if next.Enabled {
				for _, t := range next.TargetIDs {
					v := a.data.TelegramTargets[t]
					if !v.Enabled || v.Verification != TargetVerified {
						return bad(mcpaction.ErrBlocked)
					}
				}
			}
			p.Effect = "save notification rule for future events; does not send a test notification"
			run = func() (mcpaction.Outcome, error) {
				if e := a.upsertNotificationRuleLocked(next); e != nil {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				v, ok := a.data.NotificationRules[next.ID]
				if !ok || v.Name != next.Name || v.Enabled != next.Enabled || !reflect.DeepEqual(v.TargetIDs, next.TargetIDs) || !reflect.DeepEqual(v.EventTypes, next.EventTypes) {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(s.alias("notify_", next.ID), "notification_rule_saved", false), nil
			}
		case "set_delivery_rule":
			var old RoomDeliveryRule
			found := false
			for _, v := range a.data.RoomRules {
				if (s.alias("acct_", v.RoomKey) == r.Object || (selected != nil && selected.AccountID == v.RoomKey)) && (r.Platform == "" || string(v.SourcePlatform) == r.Platform) {
					if found {
						return bad(mcpaction.ErrConflict)
					}
					old = cloneRoomRule(v)
					found = true
				}
			}
			if !found {
				if selected == nil {
					return bad(mcpaction.ErrMissing)
				}
				old = RoomDeliveryRule{RoomKey: selected.AccountID, SourcePlatform: AccountPlatform(selected.Platform), SourceDisplayName: selected.DisplayName}
				p.Changes = append(p.Changes, cfgChange("rule", "absent", "create"))
			}
			// Create only for an exact configured source alias. Modify a single
			// channel and preserve the other existing delivery fields.
			next := cloneRoomRule(old)
			channel := "telegram"
			if len(r.Values) > 0 {
				if len(r.Values) != 1 {
					return bad(mcpaction.ErrInvalid)
				}
				channel = r.Values[0]
			}
			if r.Enabled == nil {
				return bad(mcpaction.ErrInvalid)
			}
			switch channel {
			case "telegram":
				if r.Related != "" {
					return bad(mcpaction.ErrInvalid)
				}
				next.TelegramEnabled = *r.Enabled
				p.Changes = append(p.Changes, cfgChange("telegram_enabled", old.TelegramEnabled, next.TelegramEnabled))
				if r.Targets != nil {
					var e error
					next.TelegramTargetIDs, e = targetIDs(r.Targets)
					if e != nil {
						return bad(e)
					}
					p.Changes = append(p.Changes, cfgChange("telegram_targets", strings.Join(s.aliases("tgt_", old.TelegramTargetIDs), ","), strings.Join(r.Targets, ",")))
				}
			case "bilibili", "acfun":
				if r.Targets != nil {
					return bad(mcpaction.ErrInvalid)
				}
				accountID := ""
				if r.Related != "" {
					v, ok := findAccount(r.Related)
					if !ok || string(v.Platform) != channel {
						return bad(mcpaction.ErrMissing)
					}
					accountID = v.ID
				}
				if channel == "bilibili" {
					next.BilibiliEnabled = *r.Enabled
					if accountID != "" {
						next.BilibiliAccountID = accountID
					}
					p.Changes = append(p.Changes, cfgChange("bilibili_enabled", old.BilibiliEnabled, next.BilibiliEnabled), cfgChange("bilibili_account", s.alias("acct_", old.BilibiliAccountID), s.alias("acct_", next.BilibiliAccountID)))
				} else {
					next.AcfunEnabled = *r.Enabled
					if accountID != "" {
						next.AcfunAccountID = accountID
					}
					p.Changes = append(p.Changes, cfgChange("acfun_enabled", old.AcfunEnabled, next.AcfunEnabled), cfgChange("acfun_account", s.alias("acct_", old.AcfunAccountID), s.alias("acct_", next.AcfunAccountID)))
				}
			default:
				return bad(mcpaction.ErrInvalid)
			}
			if e := a.validateRoomRuleLocked(next); e != nil {
				return bad(mcpaction.ErrBlocked)
			}
			for _, v := range []RoomDeliveryRule{old, next} {
				for _, t := range v.TelegramTargetIDs {
					if e := appendTarget(t, true); e != nil {
						return bad(e)
					}
				}
				for _, x := range []string{v.BilibiliAccountID, v.AcfunAccountID} {
					if e := appendAccount(x, true); e != nil {
						return bad(e)
					}
				}
			}
			p.Effect = "save source delivery rule for future work; preserve all other fields and frozen tasks"
			run = func() (mcpaction.Outcome, error) {
				if e := a.upsertRoomRuleLocked(next); e != nil {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				v, ok := a.data.RoomRules[deliveryRuleStorageKey(next.SourcePlatform, next.RoomKey)]
				if !ok || v.Version != old.Version+1 {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(r.Object, "delivery_rule_saved", false), nil
			}
		case "set_integration_enabled":
			if r.Enabled == nil {
				return bad(mcpaction.ErrInvalid)
			}
			platform := AccountPlatform(r.Object)
			// Only the single-owner store can be safely updated under one lock.
			if platform != PlatformShowroom && !((platform == PlatformTelegram || platform == PlatformBilibili || platform == PlatformAcfun) && s.d.showroomBilibili == nil) {
				return bad(mcpaction.ErrUnsupported)
			}
			old := a.platformEnabledLocked(platform)
			p.Changes = append(p.Changes, cfgChange("enabled", old, *r.Enabled))
			for _, v := range a.data.Accounts {
				if v.Platform == platform {
					if e := appendAccount(v.ID, false); e != nil {
						return bad(e)
					}
				}
			}
			if platform == PlatformTelegram {
				for _, v := range a.data.TelegramTargets {
					if e := appendTarget(v.ID, false); e != nil {
						return bad(e)
					}
				}
			}
			p.Effect = "save GotoBot integration policy only; external recorder master switch unchanged"
			run = func() (mcpaction.Outcome, error) {
				if _, e := a.setPlatformEnabledLocked(platform, *r.Enabled); e != nil || a.platformEnabledLocked(platform) != *r.Enabled {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(r.Object, "integration_policy_saved", false), nil
			}
		}
		p.Targets = cfgUniqueTargets(p.Targets)
		return p, run, unlock, nil

	case "add_recorder_room", "probe_showroom":
		a := s.d.showroomBilibili
		a.mu.Lock()
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) { a.mu.Unlock(); return fail(e) }
		if e := a.validateRecorderConfigPath(); e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		raw, _, e := a.readRawLocked()
		if e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		rooms, e := decodeShowroomRecorderRooms(raw)
		if e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		p.Revision = s.configRevision(r.Action, raw)
		if r.Action == "probe_showroom" {
			room := ""
			for _, v := range rooms {
				if s.alias("room_", v) == r.Object {
					room = v
					break
				}
			}
			if room == "" || !showroomRoomKeyPattern.MatchString(room) {
				return bad(mcpaction.ErrMissing)
			}
			p.Effect = "bounded live status request to fixed SHOWROOM public endpoint; no recording or delivery"
			return p, func() (mcpaction.Outcome, error) { return s.probeConfiguredShowroom(ctx, r.Object, room) }, a.mu.Unlock, nil
		}
		if r.Object != "new:showroom_room" || !showroomRoomKeyPattern.MatchString(r.PublicID) {
			return bad(mcpaction.ErrInvalid)
		}
		before := "absent"
		for _, v := range rooms {
			if strings.EqualFold(v, r.PublicID) {
				before = "configured"
				break
			}
		}
		p.Changes = append(p.Changes, cfgChange("room", before, r.PublicID))
		p.Effect = "save recorder room configuration and backup; requires separate approved idle restart"
		return p, func() (mcpaction.Outcome, error) {
			if _, e := a.addRecorderRoomLocked(r.PublicID); e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			newRaw, _, e := a.readRawLocked()
			if e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			vs, e := decodeShowroomRecorderRooms(newRaw)
			if e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			for _, v := range vs {
				if strings.EqualFold(v, r.PublicID) {
					return cfgApplied(s.alias("room_", v), "recorder_config_saved_restart_required", false), nil
				}
			}
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}, a.mu.Unlock, nil
	case "set_streamlink_settings", "update_streamlink_target", "probe_streamlink":
		a := s.d.streamlink
		a.mu.Lock()
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) { a.mu.Unlock(); return fail(e) }
		old, e := a.readLocked()
		if e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		p.Revision = s.configRevision(r.Action, old)
		p.Effect = "save recorder config; external recorder reload/application not confirmed"
		if r.Action == "set_streamlink_settings" {
			if r.Object != "streamlink" || r.Enabled != nil || r.Number == nil || r.Number2 == nil || validateStreamlinkSettings(*r.Number, *r.Number2) != nil {
				return bad(mcpaction.ErrInvalid)
			}
			p.Changes = append(p.Changes, cfgChange("poll_interval_seconds", old.PollIntervalSeconds, *r.Number), cfgChange("max_concurrent", old.MaxConcurrent, *r.Number2))
			return p, func() (mcpaction.Outcome, error) {
				_, e := a.updateSettingsLocked(*r.Number, *r.Number2)
				if e != nil {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				v, e := a.readLocked()
				if e != nil || v.PollIntervalSeconds != *r.Number || v.MaxConcurrent != *r.Number2 {
					return mcpaction.Outcome{}, mcpaction.ErrUncertain
				}
				return cfgApplied(r.Object, "streamlink_settings_saved", false), nil
			}, a.mu.Unlock, nil
		}
		var target StreamlinkTarget
		found := false
		for _, v := range old.Targets {
			if s.alias("slt_", v.ID) == r.Object {
				target = v
				found = true
				break
			}
		}
		if !found {
			return bad(mcpaction.ErrMissing)
		}
		if r.Action == "probe_streamlink" {
			u, e := url.Parse(target.URL)
			if e != nil || u.Scheme != "https" || u.User != nil || u.Host != "www.showroom-live.com" || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !strings.HasPrefix(u.Path, "/r/") {
				return bad(mcpaction.ErrUnsupported)
			}
			room := strings.TrimPrefix(u.Path, "/r/")
			if !showroomRoomKeyPattern.MatchString(room) {
				return bad(mcpaction.ErrUnsupported)
			}
			p.Effect = "query configured SHOWROOM provider live status; not proof of Streamlink playback; no recording"
			return p, func() (mcpaction.Outcome, error) {
				out, e := s.probeConfiguredShowroom(ctx, r.Object, room)
				out.Evidence = "showroom_provider_live_status_not_streamlink_playability"
				return out, e
			}, a.mu.Unlock, nil
		}
		// No enable toggle: changing a recorder gate could stop active recording.
		if r.Enabled != nil {
			return bad(mcpaction.ErrUnsupported)
		}
		next := target
		if r.Name != "" {
			next.DisplayName = r.Name
			p.Changes = append(p.Changes, cfgChange("display_name", mcpDisplay(target.DisplayName), next.DisplayName))
		}
		if r.Number != nil {
			next.RetryStreamsSeconds = *r.Number
			p.Changes = append(p.Changes, cfgChange("retry_streams_seconds", target.RetryStreamsSeconds, next.RetryStreamsSeconds))
		}
		if r.Number2 != nil {
			next.RetryOpenAttempts = *r.Number2
			p.Changes = append(p.Changes, cfgChange("retry_open_attempts", target.RetryOpenAttempts, next.RetryOpenAttempts))
		}
		if len(p.Changes) == 0 || validateStreamlinkTarget(next) != nil {
			return bad(mcpaction.ErrInvalid)
		}
		return p, func() (mcpaction.Outcome, error) {
			v, e := a.upsertLocked(next)
			if e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			read, e := a.readLocked()
			if e != nil || !reflect.DeepEqual(read.Targets[v.ID], v) {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			return cfgApplied(r.Object, "streamlink_target_saved", false), nil
		}, a.mu.Unlock, nil
	case "verify_account":
		a := s.d.accounts
		a.mu.Lock()
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) { a.mu.Unlock(); return fail(e) }
		var v storedAccount
		found := false
		for _, candidate := range a.data.Accounts {
			if s.alias("acct_", candidate.ID) == r.Object {
				v = candidate
				found = true
				break
			}
		}
		if !found {
			return bad(mcpaction.ErrMissing)
		}
		if v.Platform != PlatformBilibili || (v.Purpose != AccountPurposeUpload && v.Purpose != AccountPurposeBoth) {
			return bad(mcpaction.ErrUnsupported)
		}
		if !v.Enabled || v.CooldownUntil.After(time.Now()) || !a.platformEnabledLocked(v.Platform) {
			return bad(mcpaction.ErrBlocked)
		}
		path, e := s.d.y2a.cookiePath(string(v.Platform), v.ID)
		if e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Size() > maximumCookieJSONBytes {
			return bad(mcpaction.ErrUnavailable)
		}
		raw, e := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
		if e != nil || !y2aCookieFormat(raw, string(v.Platform)) {
			return bad(mcpaction.ErrBlocked)
		}
		p.Revision = s.configRevision(r.Action, v, raw)
		p.Effect = "bounded existing Y2A Bilibili authorization check; no upload, login, cookie replacement or account state mutation"
		return p, func() (mcpaction.Outcome, error) {
			probe := s.d.mcpAccountProbe
			if probe == nil {
				probe = s.d.y2a
			}
			status, e := probe.CheckAccount(ctx, string(v.Platform), v.ID)
			out := mcpaction.Outcome{State: "failed", Object: r.Object, AuthorizationState: "unknown", Evidence: "y2a_remote_check", BusinessUpdatedAt: time.Now().UTC()}
			if e == nil && status == "valid" {
				out.State = "succeeded"
				out.AuthorizationState = "valid"
			} else {
				out.ErrorCode = "authorization_unverified"
				out.NextAllowedAt = time.Now().UTC().Add(30 * time.Minute)
			}
			return out, nil
		}, a.mu.Unlock, nil
	case "set_upload_priority":
		if r.Object != "upload_priority" || len(r.Values) == 0 {
			return fail(mcpaction.ErrInvalid)
		}
		s.d.mcpPriorityMu.Lock()
		bad := func(e error) (mcpaction.Plan, configMutation, func(), error) {
			s.d.mcpPriorityMu.Unlock()
			return fail(e)
		}
		path := s.d.mcpPriorityPath
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return bad(mcpaction.ErrUnavailable)
		}
		old, e := tasks.LoadTransferPriorities(path)
		if e != nil {
			return bad(mcpaction.ErrUnavailable)
		}
		next := old
		next.Upload = nil
		prev := []string{}
		for _, v := range old.Upload {
			prev = append(prev, string(v))
		}
		for _, v := range r.Values {
			switch v {
			case "bilibili", "acfun", "telegram", "openlist", "google_drive":
			default:
				return bad(mcpaction.ErrInvalid)
			}
			next.Upload = append(next.Upload, tasks.Platform(v))
		}
		p.Revision = s.configRevision(r.Action, old)
		p.Changes = append(p.Changes, cfgChange("global_upload_order", strings.Join(prev, ","), strings.Join(r.Values, ",")))
		p.Effect = "save shared global upload order; Go manager and worker load at startup; no restart or task priority override"
		return p, func() (mcpaction.Outcome, error) {
			current, e := tasks.LoadTransferPriorities(path)
			if e != nil || s.configRevision(r.Action, current) != p.Revision {
				return mcpaction.Outcome{}, mcpaction.ErrConflict
			}
			if e := saveJSON(path, next); e != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			read, e := tasks.LoadTransferPriorities(path)
			if e != nil || !reflect.DeepEqual(read, next) {
				return mcpaction.Outcome{}, mcpaction.ErrUncertain
			}
			return cfgApplied(r.Object, "upload_priority_saved_restart_required", false), nil
		}, s.d.mcpPriorityMu.Unlock, nil
	}
	return fail(mcpaction.ErrUnsupported)
}

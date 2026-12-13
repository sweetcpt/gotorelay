package ops

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/scheduler/tasks"
)

func (s *MCPReadService) MonitorActionSupported(action string) bool {
	if s == nil || s.d == nil {
		return false
	}
	switch action {
	case "recover_instagram_pool":
		_, ok := s.d.instagramPoolRecovery.(instagramRecoveryState)
		return ok && s.d.manager != nil
	case "create_person", "rename_person":
		return s.d.sourcesTargets != nil
	case "bind_source":
		return s.d.sourcesTargets != nil && s.d.sourceRegistry != nil
	case "create_source", "set_source_enabled":
		return s.d.sourceRegistry != nil && s.d.sourceRegistry.path != ""
	case "set_monitor_config":
		return s.d.sourcesX != nil || s.d.sourcesInstagram != nil || s.d.sourcesYoutube != nil
	case "run_collector":
		native := s.d.collectorRuntime != nil && s.d.collectorRuntime.SupportsGuardedRun()
		python := pythonMonitorControlFor(s.d)
		return s.d.sourceRegistry != nil && s.d.manager != nil && (native || python != nil && python.configured())
	}
	return false
}

func (s *MCPReadService) sourceByAlias(alias string) (Source, bool) {
	for _, v := range s.d.sourceRegistry.List() {
		if s.alias("src_", v.ID) == alias {
			return v, true
		}
	}
	return Source{}, false
}
func (s *MCPReadService) personRevision(v Person) string { return s.configRevision(v) }
func (s *MCPReadService) peopleRevision(v []Person) string {
	cp := append([]Person(nil), v...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].ID < cp[j].ID })
	return s.configRevision(cp)
}
func (s *MCPReadService) sourcesRevision(v []Source) string {
	cp := append([]Source(nil), v...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].ID < cp[j].ID })
	return s.configRevision(cp)
}
func (s *MCPReadService) monitorStore(platform string) *SourcesXStore {
	switch platform {
	case "x":
		return s.d.sourcesX
	case "instagram":
		return s.d.sourcesInstagram
	case "youtube":
		return s.d.sourcesYoutube
	}
	return nil
}

func pythonMonitorStream(r mcpaction.Request, source Source) (string, error) {
	switch source.Platform {
	case "x":
		if r.Related != "" {
			return "", mcpaction.ErrInvalid
		}
		return "timeline", nil
	case "youtube":
		if r.Related != "" {
			return "", mcpaction.ErrInvalid
		}
		return "live", nil
	case "instagram":
		if r.Related != "stories" && r.Related != "feed_reels" {
			return "", mcpaction.ErrInvalid
		}
		return r.Related, nil
	default:
		return "", mcpaction.ErrUnsupported
	}
}

var mcpXHandle = regexp.MustCompile("^[a-zA-Z0-9_]{1,15}$")
var mcpIGHandle = regexp.MustCompile("^[a-zA-Z0-9_.]{1,30}$")

func requestedSource(r mcpaction.Request) (Source, error) {
	if r.Object != "new:source" || r.URL != "" || r.PublicID == "" || (r.Enabled != nil && *r.Enabled) {
		return Source{}, mcpaction.ErrInvalid
	}
	v := Source{Platform: r.Platform, AccountID: strings.ToLower(r.PublicID), DisplayName: r.Name, Enabled: false}
	switch r.Platform {
	case "x":
		if !mcpXHandle.MatchString(r.PublicID) || strings.Trim(r.PublicID, "0123456789") == "" {
			return Source{}, mcpaction.ErrInvalid
		}
		v.TargetURL = "https://x.com/" + v.AccountID
	case "instagram":
		if !mcpIGHandle.MatchString(r.PublicID) || strings.HasPrefix(r.PublicID, ".") || strings.HasSuffix(r.PublicID, ".") || strings.Contains(r.PublicID, "..") || strings.Trim(r.PublicID, "0123456789") == "" {
			return Source{}, mcpaction.ErrInvalid
		}
		v.TargetURL = "https://www.instagram.com/" + v.AccountID + "/"
	default:
		return Source{}, mcpaction.ErrUnsupported
	}
	v, e := normalizeSourceIdentity(v)
	if e != nil || validateSource(v) != nil {
		return Source{}, mcpaction.ErrInvalid
	}
	return v, nil
}

// A route revision contains the frozen actual business destination snapshots,
// including peer/account, templates and dependencies, never just display names.
func (s *MCPReadService) collectorRoute(v Source) (string, []mcpaction.Target, error) {
	task, e := s.d.manager.Plan(tasks.Task{Kind: tasks.KindForward, Source: tasks.RouteSource{Site: v.Platform, Account: v.AccountID}})
	if e != nil {
		return "", nil, mcpaction.ErrUnavailable
	}
	return s.collectorDeliveryRevision(task)
}
func (s *MCPReadService) collectorDeliveryRevision(task tasks.Task) (string, []mcpaction.Target, error) {
	ds := task.FreezeDeliveries().Deliveries
	if len(ds) == 0 || len(ds) > 16 {
		return "", nil, mcpaction.ErrUnsupported
	}
	targets := make([]mcpaction.Target, 0, len(ds))
	for i := range ds {
		if ds[i].TargetID == "" || strings.HasPrefix(ds[i].TargetID, "legacy:") {
			return "", nil, mcpaction.ErrUnsupported
		}
		targets = append(targets, cfgTarget(s.alias("tgt_", ds[i].TargetID), string(ds[i].Platform), ds[i].DisplayName, ds[i].Required))
		ds[i].UpdatedAt = time.Time{}
	}
	return s.configRevision(ds), cfgUniqueTargets(targets), nil
}

// Include the current route in source gate approval. An approved flag change
// does not itself submit work; future legitimate route edits remain separate.
func (s *MCPReadService) sourceGateRevision(v Source) (string, []mcpaction.Target, bool) {
	route := "unresolved"
	var targets []mcpaction.Target
	resolved := false
	if s.d.manager != nil {
		if rev, ts, e := s.collectorRoute(v); e == nil {
			route, targets, resolved = rev, ts, true
		}
	}
	return s.configRevision(v, route), targets, resolved
}

func (s *MCPReadService) PreviewMonitorAction(ctx context.Context, r mcpaction.Request) (mcpaction.Plan, error) {
	p := mcpaction.Plan{Action: r.Action, Object: r.Object, Changes: []mcpaction.Change{}, Targets: []mcpaction.Target{}, Effect: "save configuration; no automatic activation or restart"}
	if ctx.Err() != nil {
		return p, ctx.Err()
	}
	if !s.MonitorActionSupported(r.Action) {
		return p, mcpaction.ErrUnsupported
	}
	if e := mcpaction.ValidateRequest(r); e != nil {
		return p, e
	}
	switch r.Action {
	case "recover_instagram_pool":
		return s.previewInstagramRecovery(ctx, r, p)
	case "create_person", "rename_person", "bind_source":
		people, e := s.d.sourcesTargets.People()
		if e != nil {
			return p, mcpaction.ErrUnavailable
		}
		if r.Action == "create_person" {
			if r.Object != "new:person" || r.Name == "" {
				return p, mcpaction.ErrInvalid
			}
			p.Revision = s.peopleRevision(people)
			p.Changes = append(p.Changes, cfgChange("person", "absent", r.Name))
			return p, nil
		}
		var v Person
		found := false
		for _, a := range people {
			if s.alias("per_", a.ID) == r.Object {
				v = a
				found = true
				break
			}
		}
		if !found {
			return p, mcpaction.ErrMissing
		}
		if r.Action == "rename_person" {
			if r.Name == "" {
				return p, mcpaction.ErrInvalid
			}
			p.Revision = s.personRevision(v)
			p.Changes = append(p.Changes, cfgChange("name", mcpDisplay(v.DisplayName), r.Name))
			return p, nil
		}
		source, ok := s.sourceByAlias(r.Related)
		if !ok || !source.Enabled {
			return p, mcpaction.ErrMissing
		}
		for _, a := range people {
			for _, b := range a.Bindings {
				if (b.SourceID == source.ID || canonicalSourceOptionKey(AccountPlatform(b.Platform), b.AccountID) == canonicalSourceOptionKey(AccountPlatform(source.Platform), source.AccountID)) && a.ID != v.ID {
					return p, mcpaction.ErrConflict
				}
			}
		}
		p.Revision = s.configRevision(v, source)
		p.Changes = append(p.Changes, cfgChange("binding", "existing bindings preserved", r.Related))
		p.Effect = "save canonical person-source binding; legacy projection changes; no immediate fetch"
		return p, nil
	case "create_source":
		v, e := requestedSource(r)
		if e != nil {
			return p, e
		}
		all := s.d.sourceRegistry.ListAll(true)
		for _, x := range all {
			if x.State != SourceStateArchived && sameKey(x, v) {
				return p, mcpaction.ErrConflict
			}
		}
		p.Revision = s.sourcesRevision(all)
		p.Changes = append(p.Changes, cfgChange("public_source", "absent", v.Platform+":"+v.AccountID), cfgChange("enabled", false, false))
		p.Effect = "register a disabled public identity; does not resolve credentials or activate a collector"
		return p, nil
	case "set_source_enabled":
		if r.Enabled == nil {
			return p, mcpaction.ErrInvalid
		}
		v, ok := s.sourceByAlias(r.Object)
		if !ok {
			return p, mcpaction.ErrMissing
		}
		var resolved bool
		p.Revision, p.Targets, resolved = s.sourceGateRevision(v)
		if *r.Enabled && s.d.sourceRuntimeControl(v).Managed && !resolved {
			return p, mcpaction.ErrBlocked
		}
		p.Changes = append(p.Changes, cfgChange("enabled", v.Enabled, *r.Enabled))
		p.Effect = "save source enabled gate; existing managed runtime consults it on next poll and may enqueue deliveries to the current route; no new owner or restart"
		if !resolved {
			p.Effect += "; no safely resolved route or automatic activation established"
		}
		return p, nil
	case "set_monitor_config":
		store := s.monitorStore(r.Object)
		if store == nil || r.Number == nil || r.Number2 == nil || *r.Number < 1 || *r.Number > 100 || *r.Number2 < 1 || *r.Number2 > 1440 || r.Enabled != nil {
			return p, mcpaction.ErrInvalid
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		root, info, e := store.readRawLocked()
		if e != nil {
			return p, mcpaction.ErrUnavailable
		}
		v := store.configFromRoot(root, info.ModTime())
		p.Revision = s.configRevision(root)
		p.Changes = append(p.Changes, cfgChange("fetch_limit", v.FetchLimit, *r.Number), cfgChange("cooldown_minutes", v.CooldownMinutes, *r.Number2))
		p.Effect = "save monitor fetch and cooldown settings; preserve account and credential configuration; runtime adoption not confirmed"
		return p, nil
	case "run_collector":
		v, ok := s.sourceByAlias(r.Object)
		if !ok {
			return p, mcpaction.ErrMissing
		}
		if !v.Enabled || v.State == SourceStateArchived {
			return p, mcpaction.ErrBlocked
		}
		switch v.Platform {
		case "x", "instagram", "youtube", "tiktok":
		default:
			return p, mcpaction.ErrUnsupported
		}
		route, targets, e := s.collectorRoute(v)
		if e != nil {
			return p, e
		}
		control := s.d.sourceRuntimeControl(v)
		if !control.NativeConfigured || !control.Managed || !control.PollingEnabled || !control.EnabledApplied {
			python := pythonMonitorControlFor(s.d)
			if python == nil || !python.configured() {
				return p, mcpaction.ErrUnsupported
			}
			if control.NativeConfigured {
				return p, mcpaction.ErrConflict
			}
			stream, streamErr := pythonMonitorStream(r, v)
			if streamErr != nil {
				return p, streamErr
			}
			status, item, e := python.ResolveStream(v, stream)
			if e != nil {
				return p, e
			}
			p.Revision = s.configRevision(v, status.ConfigRevision, item.Stream, route)
			p.Targets = targets
			p.Effect = "run the existing Python monitor task in its current owner process under signed request, cooldown and frozen delivery route; new media may be queued"
			return p, nil
		}
		if r.Related != "" {
			return p, mcpaction.ErrInvalid
		}
		p.Revision = s.configRevision(v, control, route)
		p.Targets = targets
		p.Effect = "run the existing Go collector now under its source lock, cooldown and frozen delivery route; new media may be queued; no historical replay or extra notifications"
		return p, nil
	}
	return p, mcpaction.ErrUnsupported
}

func (s *MCPReadService) ApplyMonitorAction(ctx context.Context, r mcpaction.Request, expected mcpaction.Plan, id string) (mcpaction.Outcome, error) {
	p, e := s.PreviewMonitorAction(ctx, r)
	if e != nil {
		return mcpaction.Outcome{}, e
	}
	if p.Revision != expected.Revision {
		return mcpaction.Outcome{}, mcpaction.ErrConflict
	}
	conflict := func(e error) (mcpaction.Outcome, error) {
		if errors.Is(e, ErrSourceRevision) || errors.Is(e, ErrSourcesTargetsRevision) || errors.Is(e, ErrSourceBindingConflict) {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		return mcpaction.Outcome{}, mcpaction.ErrUnavailable
	}
	switch r.Action {
	case "recover_instagram_pool":
		if err := s.d.recoverInstagram(ctx, "", *r.PreviousGeneration, *r.NextGeneration, *r.NoOrphanVerified, "mcp:"+id); err != nil {
			if errors.Is(err, errInstagramRecoveryAudit) {
				return mcpaction.Outcome{}, mcpaction.ErrUnavailable
			}
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}
		return cfgApplied(r.Object, "instagram_generation_recovered", true), nil
	case "create_person":
		v, e := s.d.sourcesTargets.CreatePersonIfRevision(Person{ID: "mcp-" + id, DisplayName: r.Name, Enabled: true}, p.Revision, s.peopleRevision)
		if e != nil {
			return conflict(e)
		}
		return cfgApplied(s.alias("per_", v.ID), "person_saved", false), nil
	case "rename_person", "bind_source":
		people, e := s.d.sourcesTargets.People()
		if e != nil {
			return conflict(e)
		}
		var person Person
		found := false
		for _, v := range people {
			if s.alias("per_", v.ID) == r.Object {
				person = v
				found = true
				break
			}
		}
		if !found {
			return mcpaction.Outcome{}, mcpaction.ErrMissing
		}
		if r.Action == "rename_person" {
			v, e := s.d.sourcesTargets.RenamePersonIfRevision(person.ID, r.Name, p.Revision, s.personRevision)
			if e != nil {
				return conflict(e)
			}
			return cfgApplied(s.alias("per_", v.ID), "person_saved", false), nil
		}
		registry := s.d.sourceRegistry
		registry.mu.RLock()
		defer registry.mu.RUnlock()
		var source Source
		found = false
		for _, v := range registry.sources {
			if s.alias("src_", v.ID) == r.Related && v.Enabled && v.State != SourceStateArchived {
				source = v
				found = true
				break
			}
		}
		if !found {
			return mcpaction.Outcome{}, mcpaction.ErrMissing
		}
		rev := func(v Person) string { return s.configRevision(v, source) }
		if rev(person) != p.Revision {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		binding := PersonSourceBinding{SourceID: source.ID, Platform: source.Platform, AccountID: source.AccountID, DisplayName: source.DisplayName, Enabled: true}
		if source.Platform == "x" || source.Platform == "instagram" {
			handle, _, err := normalizeSocialIdentity(AccountPlatform(source.Platform), source.TargetURL)
			if err != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUnsupported
			}
			binding.Handle = handle
		}
		v, _, e := s.d.sourcesTargets.BindSourceToPersonIfRevision(person.ID, binding, p.Revision, rev)
		if e != nil {
			return conflict(e)
		}
		return cfgApplied(s.alias("per_", v.ID), "binding_saved", false), nil
	case "create_source":
		v, e := requestedSource(r)
		if e != nil {
			return mcpaction.Outcome{}, e
		}
		saved, e := s.d.sourceRegistry.CreateIfRevision(v, p.Revision, s.sourcesRevision)
		if e != nil {
			return conflict(e)
		}
		return cfgApplied(s.alias("src_", saved.ID), "disabled_source_saved", false), nil
	case "set_source_enabled":
		v, ok := s.sourceByAlias(r.Object)
		if !ok {
			return mcpaction.Outcome{}, mcpaction.ErrMissing
		}
		saved, e := s.d.sourceRegistry.SetEnabledIfRevision(v.ID, *r.Enabled, p.Revision, func(v Source) string { rev, _, _ := s.sourceGateRevision(v); return rev })
		if e != nil {
			return conflict(e)
		}
		c := s.d.sourceRuntimeControl(saved)
		return cfgApplied(r.Object, "source_gate_saved", c.Managed && c.EnabledApplied), nil
	case "set_monitor_config":
		st := s.monitorStore(r.Object)
		st.mu.Lock()
		defer st.mu.Unlock()
		root, info, e := st.readRawLocked()
		if e != nil {
			return conflict(e)
		}
		if s.configRevision(root) != p.Revision {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		platform := mapValue(root[st.platformKey])
		platform["cooldown_minutes"] = *r.Number2
		root[st.platformKey] = platform
		root[st.platformKey+"_fetch_limit"] = *r.Number
		if e = st.writeRawLocked(root, info); e != nil {
			return conflict(e)
		}
		after, info, e := st.readRawLocked()
		if e != nil {
			return conflict(e)
		}
		got := st.configFromRoot(after, info.ModTime())
		if got.FetchLimit != *r.Number || got.CooldownMinutes != *r.Number2 {
			return mcpaction.Outcome{State: "uncertain", ErrorCode: "monitor_readback_mismatch"}, nil
		}
		return cfgApplied(r.Object, "monitor_configuration_saved", false), nil
	case "run_collector":
		v, ok := s.sourceByAlias(r.Object)
		if !ok {
			return mcpaction.Outcome{}, mcpaction.ErrMissing
		}
		if !v.Enabled || v.State == SourceStateArchived {
			return mcpaction.Outcome{}, mcpaction.ErrBlocked
		}
		rev, _, e := s.collectorRoute(v)
		if e != nil {
			return mcpaction.Outcome{}, e
		}
		control := s.d.sourceRuntimeControl(v)
		if !control.NativeConfigured || !control.Managed || !control.PollingEnabled || !control.EnabledApplied {
			python := pythonMonitorControlFor(s.d)
			if python == nil || !python.configured() {
				return mcpaction.Outcome{}, mcpaction.ErrUnsupported
			}
			if control.NativeConfigured {
				return mcpaction.Outcome{}, mcpaction.ErrConflict
			}
			stream, streamErr := pythonMonitorStream(r, v)
			if streamErr != nil {
				return mcpaction.Outcome{}, streamErr
			}
			status, item, resolveErr := python.ResolveStream(v, stream)
			if resolveErr != nil {
				return mcpaction.Outcome{}, resolveErr
			}
			if s.configRevision(v, status.ConfigRevision, item.Stream, rev) != p.Revision {
				return mcpaction.Outcome{}, mcpaction.ErrConflict
			}
			out, runErr := python.Run(ctx, v, item.Stream, rev, id)
			if runErr != nil {
				return mcpaction.Outcome{}, runErr
			}
			out.Object = r.Object
			return out, nil
		}
		if s.configRevision(v, control, rev) != p.Revision {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		report := s.d.collectorRuntime.RunOneBySourceGuarded(ctx, nativeSourceKey(v), func(task tasks.Task) error {
			current, targets, e := s.collectorDeliveryRevision(task)
			_ = targets
			if e != nil || current != rev {
				return mcpaction.ErrConflict
			}
			if task.RoutingSource().Site != v.Platform || !strings.EqualFold(task.RoutingSource().Account, v.AccountID) {
				return mcpaction.ErrConflict
			}
			return nil
		})
		o := mcpaction.Outcome{Object: r.Object, State: "succeeded", Evidence: "collector_run_report", Handled: report.Handled, Baseline: report.Baseline}
		if report.Skipped {
			o.State = "blocked"
			o.ErrorCode = "collector_gate_or_cooldown"
		}
		if report.Error != nil && !report.Skipped {
			o.State = "uncertain"
			o.ErrorCode = "collector_failed_check_receipts"
		}
		if s.d.collectorState != nil {
			state, ok, _ := s.d.collectorState.Load(nativeSourceKey(v))
			if ok {
				o.NextAllowedAt = collectors.NextAllowedAt(state)
				o.BusinessUpdatedAt = state.UpdatedAt
			}
		}
		return o, nil
	}
	return mcpaction.Outcome{}, mcpaction.ErrUnsupported
}

package ops

import (
	"errors"
	"strings"
	"time"
)

// SourceRuntimeControl reports only the effect on an already-constructed Go
// collector. Registry persistence never claims that a legacy service changed.
type SourceRuntimeControl struct {
	SourceKey        string `json:"source_key"`
	Scope            string `json:"scope"`
	NativeConfigured bool   `json:"native_configured"`
	Managed          bool   `json:"managed"`
	StartupPaused    bool   `json:"startup_paused"`
	PollingEnabled   bool   `json:"polling_enabled"`
	EnabledApplied   bool   `json:"enabled_applied"`
	Reason           string `json:"reason"`
	EffectiveFrom    string `json:"effective_from,omitempty"`
	RegistryRevision uint64 `json:"registry_revision"`
}

type sourceRegistryView struct {
	Source
	Runtime SourceRuntimeControl `json:"runtime"`
}

// AttachCollectorSourceControl is called once after startup has constructed
// collectors and imported public native identities. The callback consults the
// registry on every poll; no independent enabled cache or background loop exists.
func (d *Dashboard) AttachCollectorSourceControl() {
	if d == nil || d.collectorRuntime == nil {
		return
	}
	d.nativeControlAttached = true
	d.collectorRuntime.SetPollingGate(d.nativePollingGate)
	// A LINK login is one shared schedule, but enabled/disabled switches
	// belong to each room. Do not mistake a room ID for its login AccountID.
	d.collectorRuntime.AttachLINKRoomPollingGate(d.nativeLINKRoomGate)
}

func (d *Dashboard) registrySourceView(source Source) sourceRegistryView {
	return sourceRegistryView{Source: source, Runtime: d.sourceRuntimeControl(source)}
}

func (d *Dashboard) registrySourceViews() []sourceRegistryView {
	sources := d.sourceRegistry.List()
	views := make([]sourceRegistryView, 0, len(sources))
	for _, source := range sources {
		views = append(views, d.registrySourceView(source))
	}
	return views
}

func nativeSourceKey(source Source) string {
	return strings.ToLower(strings.TrimSpace(source.Platform)) + ":" +
		strings.ToLower(strings.TrimPrefix(strings.TrimSpace(source.AccountID), "@"))
}

func (d *Dashboard) sourceOptionRuntimeControl(option SourceOption) SourceRuntimeControl {
	if d.sourceRegistry != nil && option.SourceID != "" {
		if source, err := d.sourceRegistry.Get(option.SourceID); err == nil {
			return d.sourceRuntimeControl(source)
		}
	}
	key := nativeSourceKey(Source{Platform: string(option.Platform), AccountID: option.AccountID})
	control := SourceRuntimeControl{SourceKey: key, Scope: "go_collector_polling", Reason: "source_not_registered"}
	if d.sourceRegistry == nil {
		control.Reason = "source_registry_unavailable"
	}
	if d.collectorRuntime != nil {
		control.NativeConfigured, control.StartupPaused = d.collectorRuntime.PollingConfig(key)
	}
	return control
}

func (d *Dashboard) sourceRuntimeControl(source Source) SourceRuntimeControl {
	key := nativeSourceKey(source)
	control := SourceRuntimeControl{
		SourceKey: key, Scope: "go_collector_polling", Reason: "requires_configuration",
		RegistryRevision: source.Revision,
	}
	if sharedLINKRoomSource(source) {
		return d.sharedLINKRoomRuntimeControl(source, control)
	}
	if d == nil || d.collectorRuntime == nil {
		return control
	}
	control.NativeConfigured, control.StartupPaused = d.collectorRuntime.PollingConfig(key)
	if !control.NativeConfigured {
		if source.Platform == "x" || source.Platform == "instagram" {
			control.Reason = "legacy_source_requires_migration"
		}
		if source.Platform == "melink" || source.Platform == "joylink" {
			for _, configured := range d.collectorRuntime.SourceKeys() {
				if strings.HasPrefix(configured, source.Platform+":") {
					control.Reason = "shared_runtime_requires_configuration"
					break
				}
			}
		}
		return control
	}
	if !d.nativeControlAttached {
		control.Reason = "control_not_attached"
		return control
	}
	expected, found := d.nativeSourceSeeds[key]
	if !found {
		return control
	}
	// Only enabled is live-mutable here. Identity/URL/room changes still need
	// a validated startup configuration, even if the old schedule exists.
	expected.Enabled = source.Enabled
	if sourceOperationalFieldsChanged(expected, source) {
		control.Reason = "configuration_mismatch"
		return control
	}
	control.Managed = true
	control.EffectiveFrom = "next_poll"
	if control.StartupPaused {
		control.EnabledApplied = !source.Enabled
		control.Reason = "startup_polling_disabled"
		return control
	}
	if source.State == SourceStateArchived || !source.Enabled {
		control.EnabledApplied = true
		control.Reason = "registry_disabled"
		return control
	}
	if reason := d.nativeSourceConfigurationBlock(source); reason != "" {
		control.Reason = reason
		return control
	}
	control.PollingEnabled = true
	control.EnabledApplied = true
	control.Reason = "enabled"
	return control
}

// This reports actual room-level gating only when an existing real LINK
// collector has received the callback and explicitly covers the room.
func (d *Dashboard) sharedLINKRoomRuntimeControl(source Source, control SourceRuntimeControl) SourceRuntimeControl {
	control.Scope = "go_collector_room_polling"
	control.Reason = "shared_runtime_requires_configuration"
	if d == nil || d.collectorRuntime == nil || !d.nativeControlAttached {
		return control
	}
	configured, paused := d.collectorRuntime.LINKRoomPollingConfig(source.Platform, source.RoomID)
	if !configured {
		return control
	}
	control.NativeConfigured = true
	control.StartupPaused = paused
	control.Managed = true
	control.EffectiveFrom = "next_poll"
	if paused {
		control.EnabledApplied = !source.Enabled
		control.Reason = "startup_polling_disabled"
		return control
	}
	if source.State == SourceStateArchived || !source.Enabled {
		control.EnabledApplied = true
		control.Reason = "registry_disabled"
		return control
	}
	if reason := d.nativeLINKRoomGateReason(source.Platform, source.RoomID); reason != "" {
		control.Reason = reason
		return control
	}
	control.EnabledApplied = true
	control.PollingEnabled = true
	control.Reason = "enabled"
	return control
}

func (d *Dashboard) nativeLINKRoomGate(platform, roomID string) error {
	if d == nil || d.collectorRuntime == nil {
		return errors.New("shared_runtime_requires_configuration")
	}
	configured, _ := d.collectorRuntime.LINKRoomPollingConfig(platform, roomID)
	if !configured {
		return errors.New("shared_runtime_requires_configuration")
	}
	if reason := d.nativeLINKRoomGateReason(platform, roomID); reason != "" {
		return errors.New(reason)
	}
	return nil
}

func (d *Dashboard) nativeLINKRoomGateReason(platform, roomID string) string {
	if d == nil || d.sourceRegistry == nil {
		return "source_registry_unavailable"
	}
	matches := 0
	var found Source
	for _, current := range d.sourceRegistry.ListAll(true) {
		if sharedLINKRoomSource(current) && current.Platform == platform &&
			strings.TrimSpace(current.RoomID) == strings.TrimSpace(roomID) {
			matches++
			found = current
		}
	}
	if matches > 1 {
		return "source_binding_conflict"
	}
	if matches == 0 {
		// A shared login can discover additional public rooms which have not
		// yet been added to Source Registry. Preserve the existing behavior,
		// but do not claim to control an unregistered room in the WebUI.
		return ""
	}
	if found.State == SourceStateArchived || !found.Enabled {
		return "registry_disabled"
	}
	return ""
}

func (d *Dashboard) nativePollingGate(sourceKey string) error {
	if seed, found := d.nativeSourceSeeds[sourceKey]; found && sharedLINKRoomSource(seed) {
		// A room ID may happen to equal the login account ID. That collision
		// does not make the public room an independent polling schedule.
		return nil
	}
	if _, managed := d.nativeSourceSeeds[sourceKey]; !managed {
		// LINK login schedules can cover multiple public room identities. A
		// room switch must not silently claim control of that shared schedule.
		platform := strings.SplitN(sourceKey, ":", 2)[0]
		if platform == "x" || platform == "instagram" || platform == "youtube" {
			return errors.New("native_configuration_unavailable")
		}
		return nil
	}
	if d.sourceRegistry == nil {
		return errors.New("source_registry_unavailable")
	}
	var selected Source
	found := false
	for _, source := range d.sourceRegistry.ListAll(true) {
		if nativeSourceKey(source) != sourceKey {
			continue
		}
		selected, found = source, true
		if source.State != SourceStateArchived {
			break
		}
	}
	if !found {
		return errors.New("registry_source_missing")
	}
	control := d.sourceRuntimeControl(selected)
	if !control.Managed || !control.PollingEnabled {
		return errors.New(control.Reason)
	}
	return nil
}

func sharedLINKRoomSource(source Source) bool {
	platform := strings.ToLower(strings.TrimSpace(source.Platform))
	return (platform == "melink" || platform == "joylink") && strings.TrimSpace(source.RoomID) != ""
}

func (d *Dashboard) nativeSourceConfigurationBlock(source Source) string {
	snapshot, reason := d.nativeSourceControlSnapshot(source)
	if reason != "" {
		return reason
	}
	if reason := snapshot.canonicalPeopleBlock(source); reason != "" {
		return reason
	}
	if source.Platform == "instagram" {
		return d.nativeInstagramStreamOwnerBlock(source, snapshot)
	}
	if d.nativeYouTubeLive[nativeSourceKey(source)] {
		return nativeYouTubeLiveOwnerFromSnapshot(source, snapshot)
	}
	return nativeLegacyOwnerFromSnapshot(source, snapshot)
}

// Both canonical controls and legacy ownership are read from one file version.
// The normal Store readers retain their legacy projection/recovery behavior.
func (d *Dashboard) nativeSourceControlSnapshot(source Source) (sourceControlSnapshot, string) {
	legacyPlatform := source.Platform == "x" || source.Platform == "instagram"
	if d.sourcesTargets == nil {
		if legacyPlatform {
			return sourceControlSnapshot{}, "legacy_ownership_unverified"
		}
		return sourceControlSnapshot{}, ""
	}
	var legacy *SourcesXStore
	switch source.Platform {
	case "x":
		legacy = d.sourcesX
	case "instagram":
		legacy = d.sourcesInstagram
	}
	if legacyPlatform && (legacy == nil || legacy.platformKey != source.Platform || legacy.path != d.sourcesTargets.path) {
		return sourceControlSnapshot{}, "legacy_ownership_unverified"
	}
	snapshot, err := d.sourcesTargets.readSourceControlSnapshot(source.Platform)
	if err != nil {
		switch {
		case errors.Is(err, errSourceControlBindingConflict):
			return sourceControlSnapshot{}, "source_binding_conflict"
		case errors.Is(err, errSourceControlPeople):
			return sourceControlSnapshot{}, "people_configuration_unverified"
		case legacyPlatform:
			return sourceControlSnapshot{}, "legacy_ownership_unverified"
		case source.Platform == "youtube":
			return sourceControlSnapshot{}, "legacy_ownership_unverified"
		default:
			return sourceControlSnapshot{}, "people_configuration_unverified"
		}
	}
	return snapshot, ""
}

// nativeLegacyOwnerBlock uses only strict legacy platform/target evidence.
// Credential-pool account IDs are not monitored target identities.
func (d *Dashboard) nativeLegacyOwnerBlock(source Source) string {
	if source.Platform != "x" && source.Platform != "instagram" {
		return ""
	}
	snapshot, reason := d.nativeSourceControlSnapshot(source)
	if reason != "" {
		return reason
	}
	return nativeLegacyOwnerFromSnapshot(source, snapshot)
}

func nativeLegacyOwnerFromSnapshot(source Source, snapshot sourceControlSnapshot) string {
	if source.Platform != "x" && source.Platform != "instagram" {
		return ""
	}
	claimedX := source.Platform == "x" && snapshot.xNativeAccounts[strings.ToLower(strings.TrimSpace(source.AccountID))]
	if !snapshot.legacyEnabled && !claimedX {
		return ""
	}
	identities, verified := nativeLegacySourceIdentities(source)
	if !verified {
		return "legacy_ownership_unverified"
	}
	if source.Platform == "x" {
		claimed, reason := nativeXAccountOwner(source, snapshot, identities)
		if reason != "" || claimed {
			return reason
		}
	}
	for _, target := range snapshot.targets {
		if !target.Enabled {
			continue
		}
		account := target.XUsername
		if source.Platform == "instagram" {
			account = target.InsUsername
		}
		if strings.TrimSpace(account) == "" {
			continue
		}
		normalizedAccount, _, err := normalizeSocialIdentity(AccountPlatform(source.Platform), account)
		if err != nil {
			return "legacy_ownership_unverified"
		}
		if identities[strings.ToLower(normalizedAccount)] {
			return "legacy_owner_conflict"
		}
	}
	return ""
}

func (d *Dashboard) nativeInstagramStreamOwnerBlock(source Source, snapshot sourceControlSnapshot) string {
	if reason := nativeInstagramBindingProof(source, snapshot); reason != "" {
		return reason
	}
	account := strings.ToLower(strings.TrimSpace(source.AccountID))
	streams := d.nativeInstagramStreams[account]
	if len(streams) == 0 {
		streams = []string{"stories"}
	}
	for _, stream := range streams {
		var claimed bool
		switch strings.ToLower(strings.TrimSpace(stream)) {
		case "stories":
			claimed = snapshot.instagramNativeStoriesAccounts[account]
		case "feed_reels":
			claimed = snapshot.instagramNativeFeedReelsAccounts[account]
		default:
			return "legacy_ownership_unverified"
		}
		if !claimed {
			return "legacy_owner_conflict"
		}
	}
	return ""
}

func nativeInstagramBindingProof(source Source, snapshot sourceControlSnapshot) string {
	account := strings.ToLower(strings.TrimSpace(source.AccountID))
	expectedHandle, _, err := normalizeSocialIdentity(PlatformInstagram, source.TargetURL)
	if err != nil || expectedHandle == "" || !snapshot.canonicalPeople || len(snapshot.people) == 0 {
		return "legacy_ownership_unverified"
	}
	matched, linked := 0, 0
	ownerPerson := ""
	for _, person := range snapshot.people {
		for _, binding := range person.Bindings {
			if !strings.EqualFold(binding.Platform, "instagram") {
				continue
			}
			bindingAccount := strings.ToLower(strings.TrimSpace(binding.AccountID))
			byID := strings.TrimSpace(binding.SourceID) == strings.TrimSpace(source.ID) && source.ID != ""
			byAccount := bindingAccount == account
			if !byID && !byAccount {
				continue
			}
			if byID && !byAccount || !byAccount || binding.SourceID != "" && !byID || !person.Enabled || !binding.Enabled {
				return "source_binding_conflict"
			}
			handle, _, parseErr := normalizeSocialIdentity(PlatformInstagram, binding.Handle)
			if parseErr != nil || !strings.EqualFold(handle, expectedHandle) {
				return "legacy_ownership_unverified"
			}
			if ownerPerson != "" && ownerPerson != person.ID {
				return "source_binding_conflict"
			}
			ownerPerson = person.ID
			matched++
			if byID {
				linked++
			}
		}
	}
	if matched == 0 || linked != 1 {
		return "legacy_ownership_unverified"
	}
	for _, target := range snapshot.targets {
		if !target.Enabled || strings.TrimSpace(target.InsUsername) == "" {
			continue
		}
		legacyHandle, _, parseErr := normalizeSocialIdentity(PlatformInstagram, target.InsUsername)
		if parseErr != nil {
			return "legacy_ownership_unverified"
		}
		if strings.EqualFold(legacyHandle, expectedHandle) {
			return "legacy_owner_conflict"
		}
	}
	return ""
}

func nativeYouTubeLiveOwnerFromSnapshot(source Source, snapshot sourceControlSnapshot) string {
	account := strings.ToLower(strings.TrimSpace(source.AccountID))
	if account == "" {
		return "legacy_ownership_unverified"
	}
	if !snapshot.youtubeNativeAccounts[account] {
		return "legacy_owner_conflict"
	}
	expected, ok := youtubeSourceLocator(source.TargetURL)
	if !ok || len(snapshot.people) == 0 {
		return "legacy_ownership_unverified"
	}
	ownerPerson := ""
	linked := false
	for _, person := range snapshot.people {
		if !person.Enabled {
			continue
		}
		for _, binding := range person.Bindings {
			if binding.Platform != "youtube" || !binding.Enabled {
				continue
			}
			bindingAccount := strings.ToLower(strings.TrimSpace(binding.AccountID))
			locatorValue := strings.TrimSpace(binding.Handle)
			if locatorValue == "" {
				locatorValue = binding.AccountID
			}
			locator, validLocator := youtubeSourceLocator(locatorValue)
			matchesAccount := bindingAccount == account
			matchesIdentity := validLocator && locator == expected
			if !matchesAccount && !matchesIdentity {
				continue
			}
			if !matchesAccount || !matchesIdentity || (binding.SourceID != "" && binding.SourceID != source.ID) {
				return "legacy_owner_conflict"
			}
			if ownerPerson != "" && ownerPerson != person.ID {
				return "legacy_owner_conflict"
			}
			ownerPerson = person.ID
			if binding.SourceID == source.ID {
				linked = true
			}
		}
	}
	if ownerPerson == "" || !linked {
		return "legacy_ownership_unverified"
	}
	return ""
}

func youtubeSourceLocator(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	if strings.Contains(value, "://") {
		parsed, err := parseSafeHTTPURL(value)
		if err != nil || !sourceIdentityURLHostAllowed(PlatformYouTube, parsed.Hostname()) || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", false
		}
		segments := nonEmptyPathSegments(parsed.Path)
		switch {
		case len(segments) == 1 && strings.HasPrefix(segments[0], "@"):
			value = segments[0]
		case len(segments) == 2 && (segments[0] == "channel" || segments[0] == "c" || segments[0] == "user"):
			value = segments[1]
		default:
			return "", false
		}
	}
	value = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(value), "@"))
	if len(value) < 3 || strings.Trim(value, "abcdefghijklmnopqrstuvwxyz0123456789_-.") != "" {
		return "", false
	}
	return value, true
}

func nativeXAccountOwner(source Source, snapshot sourceControlSnapshot, identities map[string]bool) (bool, string) {
	account := strings.ToLower(strings.TrimSpace(source.AccountID))
	claimed := snapshot.xNativeAccounts[account]
	locator := source.TargetURL
	if strings.TrimSpace(locator) == "" {
		locator = source.AccountID
	}
	expectedHandle, _, _ := normalizeSocialIdentity("x", locator)
	linked := false
	for _, person := range snapshot.people {
		if !person.Enabled {
			continue
		}
		for _, binding := range person.Bindings {
			if binding.Platform != "x" || !binding.Enabled {
				continue
			}
			sameAccount := strings.EqualFold(binding.AccountID, account)
			locator := binding.Handle
			if strings.TrimSpace(locator) == "" {
				locator = binding.AccountID
			}
			handle, _, err := normalizeSocialIdentity("x", locator)
			if !sameAccount && (err != nil || !identities[strings.ToLower(handle)]) {
				continue
			}
			if !claimed || !sameAccount {
				return false, "legacy_owner_conflict"
			}
			if err != nil || expectedHandle == "" || !strings.EqualFold(handle, expectedHandle) ||
				(binding.SourceID != "" && binding.SourceID != source.ID) {
				return false, "legacy_ownership_unverified"
			}
			if binding.SourceID != "" {
				linked = true
			}
		}
	}
	if !claimed {
		return false, ""
	}
	cutoff, err := time.Parse(time.RFC3339, strings.TrimSpace(source.StartDate))
	if !linked || err != nil || cutoff.IsZero() {
		return false, "legacy_ownership_unverified"
	}
	return true, ""
}

// A stable numeric account ID is not an X/Instagram profile handle. Require
// the verified profile locator to connect that identity to legacy targets.
// Non-numeric account handles and profile URLs must agree; ambiguity blocks.
func nativeLegacySourceIdentities(source Source) (map[string]bool, bool) {
	accountID := strings.TrimSpace(source.AccountID)
	if accountID == "" {
		return nil, false
	}
	identities := map[string]bool{strings.ToLower(accountID): true}
	profileHandle := ""
	if strings.TrimSpace(source.TargetURL) != "" {
		handle, _, err := normalizeSocialIdentity(AccountPlatform(source.Platform), source.TargetURL)
		if err != nil {
			return nil, false
		}
		profileHandle = strings.ToLower(handle)
		identities[profileHandle] = true
	}
	if strings.Trim(accountID, "0123456789") == "" {
		return identities, profileHandle != ""
	}
	handle, _, err := normalizeSocialIdentity(AccountPlatform(source.Platform), accountID)
	if err != nil {
		return nil, false
	}
	handle = strings.ToLower(handle)
	if profileHandle != "" && profileHandle != handle {
		return nil, false
	}
	identities[handle] = true
	return identities, true
}

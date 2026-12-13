// Package ops provides the management-plane representation of monitored
// sources. This catalog deliberately describes public identities (rooms,
// channels and handles), not login accounts or credential files.
package ops

import (
	"net/url"
	"sort"
	"strings"
	"unicode"
)

// ImportLegacySourceMetadata projects the configured legacy stores into the
// public registry. It never mutates those stores and skips entries that lack
// safe public identity fields.
func (d *Dashboard) ImportLegacySourceMetadata() SourceImportReport {
	if d == nil || d.sourceRegistry == nil {
		return SourceImportReport{Errors: []string{"source registry unavailable"}}
	}
	var seeds []Source
	if d.sourcesTargets != nil {
		if people, err := d.sourcesTargets.People(); err == nil {
			for _, person := range people {
				for _, binding := range person.Bindings {
					platform := strings.ToLower(strings.TrimSpace(binding.Platform))
					if platform != "x" && platform != "instagram" && platform != "youtube" && platform != "showroom" && platform != "streamlink" {
						continue
					}
					seed := Source{Platform: platform, AccountID: binding.AccountID, DisplayName: firstNonEmpty(binding.DisplayName, person.DisplayName, binding.AccountID), Enabled: person.Enabled && binding.Enabled}
					if platform == "showroom" {
						seed.RoomID = firstNonEmpty(binding.AccountID, binding.Handle)
					} else {
						seed.TargetURL = legacyProfileURL(platform, firstNonEmpty(binding.Handle, binding.AccountID))
					}
					seeds = append(seeds, seed)
				}
			}
		}
	}
	if d.showroom != nil {
		for _, room := range d.showroom.Read().Rooms {
			seeds = append(seeds, Source{Platform: "showroom", AccountID: room.RoomKey, RoomID: room.RoomKey, DisplayName: room.DisplayName, Enabled: true})
		}
	}
	if d.streamlink != nil {
		if targets, err := d.streamlink.Targets(); err == nil {
			for _, target := range targets {
				seeds = append(seeds, Source{Platform: "streamlink", AccountID: target.ID, TargetURL: target.URL, DisplayName: target.DisplayName, Enabled: target.Enabled})
			}
		}
	}
	return d.sourceRegistry.ImportLegacySources(seeds)
}

// SetNativeSourceSeeds imports the already-sanitized native collector source
// projection supplied by startup. Only Source's public fields are accepted.
func (d *Dashboard) SetNativeSourceSeeds(sources []Source) SourceImportReport {
	if d == nil {
		return SourceImportReport{Errors: []string{"source registry unavailable"}}
	}
	// Startup snapshots contain only public configuration, never credential refs.
	// They bound which registry identities can control an existing collector.
	d.nativeSourceSeeds = make(map[string]Source)
	seeds := make([]Source, 0, len(sources))
	var seedErrors []string
	for _, source := range sources {
		source = publicSource(source)
		platform := strings.ToLower(strings.TrimSpace(source.Platform))
		if strings.TrimSpace(source.TargetURL) == "" {
			switch platform {
			case "x", "instagram":
				account := strings.TrimSpace(source.AccountID)
				if account != "" && strings.Trim(account, "0123456789") == "" {
					// A numeric stable ID is never a guessed profile handle.
					seedErrors = append(seedErrors, "numeric social account ID requires an explicit profile target URL")
					continue
				}
				source.TargetURL = legacyProfileURL(platform, source.AccountID)
			case "youtube":
				source.TargetURL = legacyProfileURL(platform, source.AccountID)
			case "tiktok":
				account := strings.TrimSpace(source.AccountID)
				if account != "" && !strings.ContainsAny(account, "/?#") {
					source.TargetURL = "https://www.tiktok.com/@" + strings.TrimPrefix(account, "@")
				}
			}
		}
		normalized, err := normalizeSourceIdentity(source)
		if err == nil && validateSource(normalized) == nil {
			d.nativeSourceSeeds[nativeSourceKey(normalized)] = normalized
		}
		seeds = append(seeds, source)
	}
	if d.sourceRegistry == nil {
		return SourceImportReport{Errors: []string{"source registry unavailable"}}
	}
	report := d.sourceRegistry.ImportLegacySources(seeds)
	report.Skipped += len(seedErrors)
	report.Errors = append(report.Errors, seedErrors...)
	return report
}

// SetNativeYouTubeLiveSources records which existing YouTube schedules also
// perform opt-in live discovery. This is startup-only private control metadata;
// it is not persisted in or exposed through Source Registry.
func (d *Dashboard) SetNativeYouTubeLiveSources(sources []Source) {
	if d == nil {
		return
	}
	d.nativeYouTubeLive = make(map[string]bool)
	for _, source := range sources {
		if strings.EqualFold(strings.TrimSpace(source.Platform), "youtube") && strings.TrimSpace(source.AccountID) != "" {
			d.nativeYouTubeLive[nativeSourceKey(source)] = true
		}
	}
}

// SetNativeInstagramStreams records the per-account Go discovery streams from
// startup config. Ownership remains verified against the shared Monitor YAML
// on every poll; this map only defines which stream claims are required.
func (d *Dashboard) SetNativeInstagramStreams(streams map[string][]string) {
	if d == nil {
		return
	}
	d.nativeInstagramStreams = make(map[string][]string, len(streams))
	for account, values := range streams {
		key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(account), "@"))
		if key == "" {
			continue
		}
		if len(values) == 0 {
			values = []string{"stories"}
		}
		d.nativeInstagramStreams[key] = append([]string(nil), values...)
	}
}

func legacyProfileURL(platform, handle string) string {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return ""
	}
	u, err := url.Parse(handle)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		return u.String()
	}
	if strings.ContainsAny(handle, "/?#") {
		return ""
	}
	name := strings.TrimPrefix(handle, "@")
	if name == "" || !safeLegacyHandle(name) {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "x":
		return "https://x.com/" + name
	case "instagram":
		return "https://www.instagram.com/" + name
	case "youtube":
		if strings.HasPrefix(name, "UC") {
			return "https://www.youtube.com/channel/" + name
		}
		return "https://www.youtube.com/@" + name
	default:
		return ""
	}
}

func safeLegacyHandle(value string) bool {
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// SourceOption is the API-safe selectable identity shown by People and
// Delivery. It represents a monitored account/room, not a login credential.
type SourceOption struct {
	Platform          AccountPlatform       `json:"platform"`
	PlatformLabel     string                `json:"platform_label"`
	AccountID         string                `json:"account_id"`
	DisplayName       string                `json:"display_name"`
	Handle            string                `json:"handle,omitempty"`
	PersonID          string                `json:"person_id,omitempty"`
	PersonDisplayName string                `json:"person_display_name,omitempty"`
	BindingID         string                `json:"binding_id,omitempty"`
	SourceID          string                `json:"source_id,omitempty"`
	RegistryState     SourceState           `json:"registry_state,omitempty"`
	RegistryRevision  uint64                `json:"registry_revision,omitempty"`
	Legacy            bool                  `json:"legacy,omitempty"`
	BindingConflict   bool                  `json:"binding_conflict,omitempty"`
	Enabled           bool                  `json:"enabled"`
	Bound             bool                  `json:"bound"`
	Runtime           *SourceRuntimeControl `json:"runtime,omitempty"`
}

// PlatformDisplayName returns the human-readable label used by People and
// Delivery selectors while the API continues to persist the stable platform ID.
func PlatformDisplayName(platform AccountPlatform) string {
	switch platform {
	case PlatformTelegram:
		return "Telegram"
	case PlatformX:
		return "X（Twitter）"
	case PlatformInstagram:
		return "Instagram"
	case PlatformYouTube:
		return "YouTube"
	case PlatformShowroom:
		return "Showroom"
	case PlatformStreamlink:
		return "Streamlink 通用录制"
	case PlatformMELink:
		return "ME LINK"
	case PlatformJOYLink:
		return "JOY LINK"
	case PlatformTikTok:
		return "TikTok"
	case PlatformTikTokLive:
		return "TikTok Live"
	case PlatformBilibili:
		return "哔哩哔哩"
	case PlatformAcfun:
		return "AcFun"
	default:
		value := strings.TrimSpace(string(platform))
		if value == "" {
			return "未知平台"
		}
		return value
	}
}

func sourceOptionKey(platform AccountPlatform, accountID string) string {
	return strings.ToLower(strings.TrimSpace(string(platform))) + "\x00" + strings.ToLower(strings.TrimSpace(accountID))
}

func canonicalSourceOptionKey(platform AccountPlatform, accountID string) string {
	accountID = strings.TrimSpace(accountID)
	if platform == PlatformX || platform == PlatformInstagram {
		if username, _, err := normalizeSocialIdentity(platform, accountID); err == nil {
			accountID = strings.ToLower(username)
		}
	}
	return sourceOptionKey(platform, accountID)
}

func assignSourceOptionOwner(option SourceOption, person Person, binding PersonSourceBinding) SourceOption {
	// Multiple owners must remain a visible conflict. The projection must not
	// silently choose an owner or mutate the underlying People YAML.
	if option.BindingConflict {
		return option
	}
	if (option.PersonID != "" && option.PersonID != person.ID) ||
		canonicalSourceOptionKey(option.Platform, option.AccountID) != canonicalSourceOptionKey(AccountPlatform(binding.Platform), binding.AccountID) ||
		(option.SourceID != "" && binding.SourceID != "" && option.SourceID != binding.SourceID) {
		option.BindingConflict = true
		option.Enabled = false
		option.PersonID = ""
		option.PersonDisplayName = ""
		option.BindingID = ""
		option.Bound = true
		return option
	}
	option.DisplayName = firstNonEmpty(binding.DisplayName, person.DisplayName, option.DisplayName)
	option.Handle = firstNonEmpty(binding.Handle, option.Handle)
	option.PersonID, option.PersonDisplayName = person.ID, person.DisplayName
	// A legacy shadow with no SourceID must never replace the unique
	// existing Registry binding shown in the delivery rule editor.
	if option.BindingID == "" || option.SourceID == "" || binding.SourceID != "" {
		option.BindingID = binding.ID
	}
	option.Enabled = option.Enabled && person.Enabled && binding.Enabled
	option.Bound = true
	return option
}

func (d *Dashboard) sourceOptions() ([]SourceOption, error) {
	byKey := map[string]SourceOption{}
	registryKeys := map[string]string{}
	if d.sourceRegistry != nil {
		for _, source := range d.sourceRegistry.List() {
			platform := AccountPlatform(source.Platform)
			// ME LINK and JOY LINK credentials identify a login profile, while
			// delivery rules must select a concrete room. Do not surface a stale
			// login-profile-only registry item as a second monitored source.
			if (platform == PlatformMELink || platform == PlatformJOYLink) && strings.TrimSpace(source.RoomID) == "" {
				continue
			}
			key := canonicalSourceOptionKey(platform, source.AccountID)
			byKey[key] = SourceOption{
				Platform:         platform,
				PlatformLabel:    PlatformDisplayName(platform),
				AccountID:        source.AccountID,
				DisplayName:      firstNonEmpty(source.DisplayName, source.AccountID),
				Handle:           firstNonEmpty(source.TargetURL, source.RoomID),
				SourceID:         source.ID,
				RegistryState:    source.State,
				RegistryRevision: source.Revision,
				Enabled:          source.Enabled,
			}
			registryKeys[source.ID] = key
		}
	}
	if d.sourcesTargets != nil {
		people, err := d.sourcesTargets.People()
		if err != nil {
			return nil, err
		}
		for _, person := range people {
			for _, binding := range person.Bindings {
				platform := AccountPlatform(binding.Platform)
				if binding.SourceID != "" {
					if key, exists := registryKeys[strings.TrimSpace(binding.SourceID)]; exists {
						byKey[key] = assignSourceOptionOwner(byKey[key], person, binding)
						continue
					}
				}
				optionKey := canonicalSourceOptionKey(platform, binding.AccountID)
				if registryKey, registryExists := byKey[optionKey]; registryExists && registryKey.SourceID != "" {
					byKey[optionKey] = assignSourceOptionOwner(registryKey, person, binding)
					continue
				}
				if current, exists := byKey[optionKey]; exists {
					// Runtime-only sources (Showroom, Streamlink and native
					// collector keys) also share the same canonical identity.
					byKey[optionKey] = assignSourceOptionOwner(current, person, binding)
					continue
				}
				option := SourceOption{
					Platform:          platform,
					PlatformLabel:     PlatformDisplayName(platform),
					AccountID:         binding.AccountID,
					DisplayName:       firstNonEmpty(binding.DisplayName, person.DisplayName, binding.Handle, binding.AccountID),
					Handle:            binding.Handle,
					PersonID:          person.ID,
					PersonDisplayName: person.DisplayName,
					BindingID:         binding.ID,
					Legacy:            true,
					Enabled:           person.Enabled && binding.Enabled,
					Bound:             true,
				}
				byKey[optionKey] = option
			}
		}
	}
	if d.streamlink != nil {
		targets, err := d.streamlink.Targets()
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			key := sourceOptionKey(PlatformStreamlink, target.ID)
			if existing, exists := byKey[key]; exists {
				existing.DisplayName = firstNonEmpty(existing.DisplayName, target.DisplayName)
				existing.Handle = firstNonEmpty(existing.Handle, streamlinkURLLabel(target.URL))
				existing.Enabled = existing.Enabled && target.Enabled
				byKey[key] = existing
				continue
			}
			byKey[key] = SourceOption{
				Platform:      PlatformStreamlink,
				PlatformLabel: PlatformDisplayName(PlatformStreamlink),
				AccountID:     target.ID,
				DisplayName:   firstNonEmpty(target.DisplayName, target.ID),
				Handle:        streamlinkURLLabel(target.URL),
				Enabled:       target.Enabled,
				Bound:         false,
			}
		}
	}
	if d.showroom != nil {
		for _, room := range d.showroom.Read().Rooms {
			key := sourceOptionKey(PlatformShowroom, room.RoomKey)
			if _, exists := byKey[key]; exists {
				continue
			}
			byKey[key] = SourceOption{
				Platform:      PlatformShowroom,
				PlatformLabel: PlatformDisplayName(PlatformShowroom),
				AccountID:     room.RoomKey,
				DisplayName:   firstNonEmpty(room.DisplayName, room.RoomKey),
				Handle:        room.RoomKey,
				Enabled:       true,
				Bound:         false,
			}
		}
	}
	// Native collectors already expose their configured source identities
	// through Runtime.SourceKeys(). Surface those identities in the management
	// catalog so operators can attach the existing delivery-rule capability to
	// TikTok and TikTok Live without inventing a second collector configuration
	// store in the dashboard. ME LINK and JOY LINK use account IDs for their
	// login profile, so their concrete rooms are seeded separately at startup.
	if d.collectorRuntime != nil {
		for _, sourceKey := range d.collectorRuntime.SourceKeys() {
			parts := strings.SplitN(strings.TrimSpace(sourceKey), ":", 2)
			if len(parts) != 2 {
				continue
			}
			platform := AccountPlatform(strings.ToLower(strings.TrimSpace(parts[0])))
			accountID := strings.TrimSpace(parts[1])
			if accountID == "" {
				continue
			}
			switch platform {
			case PlatformTikTok, PlatformTikTokLive:
			default:
				continue
			}
			key := sourceOptionKey(platform, accountID)
			if _, exists := byKey[key]; exists {
				continue
			}
			byKey[key] = SourceOption{
				Platform:      platform,
				PlatformLabel: PlatformDisplayName(platform),
				AccountID:     accountID,
				DisplayName:   accountID,
				Handle:        sourceKey,
				Enabled:       true,
				Bound:         false,
			}
		}
	}
	out := make([]SourceOption, 0, len(byKey))
	for _, option := range byKey {
		control := d.sourceOptionRuntimeControl(option)
		option.Runtime = &control
		out = append(out, option)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].SourceID != "") != (out[j].SourceID != "") {
			return out[i].SourceID != ""
		}
		if out[i].Platform == out[j].Platform {
			if out[i].DisplayName == out[j].DisplayName {
				return out[i].AccountID < out[j].AccountID
			}
			return out[i].DisplayName < out[j].DisplayName
		}
		return out[i].PlatformLabel < out[j].PlatformLabel
	})
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func streamlinkURLLabel(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		value = parsed.String()
	}
	if len(value) > 96 {
		return value[:93] + "..."
	}
	return value
}

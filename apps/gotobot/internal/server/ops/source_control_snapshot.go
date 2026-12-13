package ops

import (
	"gotobot/internal/media"

	"bytes"
	"errors"
	"io"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	errSourceControlConfig          = errors.New("source control configuration unavailable")
	errSourceControlPeople          = errors.New("canonical people configuration invalid")
	errSourceControlLegacy          = errors.New("legacy owner configuration invalid")
	errSourceControlBindingConflict = errors.New("canonical source binding conflict")
)

// This snapshot is used only by native polling admission. It does not project
// legacy targets into canonical People or recover/replace a missing config file.
type sourceControlSnapshot struct {
	canonicalPeople                  bool
	people                           []Person
	targets                          []MonitorTarget
	legacyEnabled                    bool
	xNativeAccounts                  map[string]bool
	instagramNativeStoriesAccounts   map[string]bool
	instagramNativeFeedReelsAccounts map[string]bool
	youtubeNativeAccounts            map[string]bool
}

func (s *SourcesTargetsStore) readSourceControlSnapshot(platform string) (sourceControlSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return sourceControlSnapshot{}, errSourceControlConfig
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var root map[string]interface{}
	if err := decoder.Decode(&root); err != nil || root == nil {
		return sourceControlSnapshot{}, errSourceControlConfig
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		return sourceControlSnapshot{}, errSourceControlConfig
	}
	var snapshot sourceControlSnapshot
	rawPeople, present := root["people"]
	snapshot.canonicalPeople = present
	if present {
		snapshot.people, err = strictControlPeople(rawPeople)
		if err != nil {
			return sourceControlSnapshot{}, err
		}
	}
	if platform != "x" && platform != "instagram" && platform != "youtube" {
		return snapshot, nil
	}
	// Missing optional switches retain the legacy default of enabled. Explicit
	// non-boolean values cannot prove that the old monitor has relinquished work.
	snapshot.legacyEnabled = true
	if rawPlatform, exists := root[platform]; exists {
		settings, ok := rawPlatform.(map[string]interface{})
		if !ok {
			return sourceControlSnapshot{}, errSourceControlLegacy
		}
		if rawEnabled, exists := settings["enabled"]; exists {
			if snapshot.legacyEnabled, ok = rawEnabled.(bool); !ok {
				return sourceControlSnapshot{}, errSourceControlLegacy
			}
		}
	}
	if platform == "x" {
		// Monitor's historical top-level switch takes precedence.
		if rawEnabled, exists := root["x_enabled"]; exists {
			var valid bool
			if snapshot.legacyEnabled, valid = rawEnabled.(bool); !valid {
				return sourceControlSnapshot{}, errSourceControlLegacy
			}
		}
		if settings, ok := root["x"].(map[string]interface{}); ok {
			if rawAccounts, exists := settings["native_owner_account_ids"]; exists {
				snapshot.xNativeAccounts, err = readXNativeAccounts(rawAccounts)
				if err != nil {
					return sourceControlSnapshot{}, err
				}
			}
		}
	}
	if platform == "youtube" {
		if settings, ok := root["youtube"].(map[string]interface{}); ok {
			if rawAccounts, exists := settings["native_owner_account_ids"]; exists {
				snapshot.youtubeNativeAccounts, err = readStrictNativeAccounts(rawAccounts)
				if err != nil {
					return sourceControlSnapshot{}, err
				}
			}
		}
	}
	if platform == "instagram" {
		if settings, ok := root["instagram"].(map[string]interface{}); ok {
			if rawAccounts, exists := settings["native_owner_account_ids"]; exists {
				snapshot.instagramNativeStoriesAccounts, err = readStrictNativeAccounts(rawAccounts)
				if err != nil {
					return sourceControlSnapshot{}, err
				}
			}
			if rawAccounts, exists := settings["native_owner_feed_reels_account_ids"]; exists {
				snapshot.instagramNativeFeedReelsAccounts, err = readStrictNativeAccounts(rawAccounts)
				if err != nil {
					return sourceControlSnapshot{}, err
				}
			}
		}
	}
	if platform != "youtube" {
		if rawTargets, exists := root["targets"]; exists {
			snapshot.targets, err = strictControlTargets(rawTargets)
			if err != nil {
				return sourceControlSnapshot{}, err
			}
		}
	}
	return snapshot, nil
}

func readXNativeAccounts(raw interface{}) (map[string]bool, error) {
	return readStrictNativeAccounts(raw)
}

func readStrictNativeAccounts(raw interface{}) (map[string]bool, error) {
	items, ok := raw.([]interface{})
	if !ok {
		return nil, errSourceControlLegacy
	}
	accounts := make(map[string]bool, len(items))
	for _, item := range items {
		rawID, ok := item.(string)
		account := strings.ToLower(strings.TrimSpace(rawID))
		if !ok || !safeEntityID(account) || accounts[account] {
			return nil, errSourceControlLegacy
		}
		accounts[account] = true
	}
	return accounts, nil
}

func controlStringField(value map[string]interface{}, key string) (string, bool) {
	raw, present := value[key]
	if !present || raw == nil {
		return "", true
	}
	text, ok := raw.(string)
	return strings.TrimSpace(text), ok
}

func controlEnabledField(value map[string]interface{}) (bool, bool) {
	raw, present := value["enabled"]
	if !present {
		return true, true
	}
	enabled, ok := raw.(bool)
	return enabled, ok
}

func strictControlTargets(raw interface{}) ([]MonitorTarget, error) {
	items, ok := raw.([]interface{})
	if !ok {
		return nil, errSourceControlLegacy
	}
	targets := make([]MonitorTarget, 0, len(items))
	for _, item := range items {
		value, ok := item.(map[string]interface{})
		if !ok {
			return nil, errSourceControlLegacy
		}
		enabled, validEnabled := controlEnabledField(value)
		x, validX := controlStringField(value, "x_username")
		instagram, validInstagram := controlStringField(value, "ins_username")
		if !validEnabled || !validX || !validInstagram {
			return nil, errSourceControlLegacy
		}
		// Name is display metadata. A missing name must not silently drop an
		// otherwise active legacy account from the ownership check.
		targets = append(targets, MonitorTarget{XUsername: x, InsUsername: instagram, Enabled: enabled})
	}
	return targets, nil
}

func strictControlPeople(raw interface{}) ([]Person, error) {
	items, ok := raw.([]interface{})
	if !ok {
		return nil, errSourceControlPeople
	}
	for _, item := range items {
		value, ok := item.(map[string]interface{})
		if !ok {
			return nil, errSourceControlPeople
		}
		for _, key := range []string{"id", "display_name"} {
			if _, ok := controlStringField(value, key); !ok {
				return nil, errSourceControlPeople
			}
		}
		if _, ok := controlEnabledField(value); !ok {
			return nil, errSourceControlPeople
		}
		if rawBindings, present := value["bindings"]; present {
			bindings, ok := rawBindings.([]interface{})
			if !ok {
				return nil, errSourceControlPeople
			}
			for _, rawBinding := range bindings {
				binding, ok := rawBinding.(map[string]interface{})
				if !ok {
					return nil, errSourceControlPeople
				}
				for _, key := range []string{"id", "source_id", "platform", "account_id", "handle", "display_name"} {
					if _, ok := controlStringField(binding, key); !ok {
						return nil, errSourceControlPeople
					}
				}
				if _, ok := controlEnabledField(binding); !ok {
					return nil, errSourceControlPeople
				}
			}
		}
	}
	people, err := decodePeople(raw, time.Time{})
	if err != nil {
		return nil, errSourceControlPeople
	}
	peopleIDs, bindingIDs := map[string]bool{}, map[string]bool{}
	sourceIDs := map[string]bool{}
	// The production People file can contain a historical same-person,
	// same-account unlinked binding next to its newer Source Registry binding.
	// These aliases must NOT be interpreted as two people or two sources, and
	// must not silently drop either control's disabled state.
	type bindingOwner struct {
		personID string
		binding  PersonSourceBinding
	}
	accounts := map[string][]bindingOwner{}
	for personIndex := range people {
		person := &people[personIndex]
		if peopleIDs[person.ID] {
			return nil, errSourceControlBindingConflict
		}
		peopleIDs[person.ID] = true
		for bindingIndex := range person.Bindings {
			binding := &person.Bindings[bindingIndex]
			binding.SourceID = strings.TrimSpace(binding.SourceID)
			key := sourceControlAccountKey(binding.Platform, binding.AccountID)
			if bindingIDs[binding.ID] || (binding.SourceID != "" && sourceIDs[binding.SourceID]) {
				return nil, errSourceControlBindingConflict
			}
			if binding.SourceID != "" && !safeEntityID(binding.SourceID) {
				return nil, errSourceControlPeople
			}
			bindingIDs[binding.ID] = true
			accounts[key] = append(accounts[key], bindingOwner{personID: person.ID, binding: *binding})
			if binding.SourceID != "" {
				sourceIDs[binding.SourceID] = true
			}
		}
	}
	for _, candidates := range accounts {
		if len(candidates) <= 1 {
			continue
		}
		if len(candidates) != 2 || candidates[0].personID != candidates[1].personID ||
			candidates[0].binding.Enabled != candidates[1].binding.Enabled {
			return nil, errSourceControlBindingConflict
		}
		first, second := candidates[0].binding, candidates[1].binding
		if !strings.EqualFold(strings.TrimPrefix(first.Handle, "@"), strings.TrimPrefix(second.Handle, "@")) ||
			(first.SourceID == "") == (second.SourceID == "") {
			return nil, errSourceControlBindingConflict
		}
	}
	return people, nil
}

// Stable account identity follows the Registry's platform/account comparison.
// Handles, profile URLs and aliases are deliberately not alternative join keys.
func sourceControlAccountKey(platform, accountID string) string {
	return strings.ToLower(strings.TrimSpace(platform)) + "\x00" + strings.ToLower(strings.TrimSpace(accountID))
}

func (snapshot sourceControlSnapshot) canonicalPeopleBlock(source Source) string {
	if !snapshot.canonicalPeople {
		return ""
	}
	key := sourceControlAccountKey(source.Platform, source.AccountID)
	matched := false
	linked := 0
	personEnabled, bindingEnabled := true, true
	for _, person := range snapshot.people {
		for _, binding := range person.Bindings {
			byID := binding.SourceID != "" && binding.SourceID == source.ID
			byAccount := sourceControlAccountKey(binding.Platform, binding.AccountID) == key
			if !byID && !byAccount {
				continue
			}
			if !byAccount || (binding.SourceID != "" && binding.SourceID != source.ID) {
				return "source_binding_conflict"
			}
			if byID {
				linked++
			}
			matched = true
			personEnabled = personEnabled && person.Enabled
			bindingEnabled = bindingEnabled && binding.Enabled
		}
	}
	if matched && linked > 1 {
		return "source_binding_conflict"
	}
	if !personEnabled {
		return "person_disabled"
	}
	if !bindingEnabled {
		return "binding_disabled"
	}
	return ""
}

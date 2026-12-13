package ops

import (
	"gotobot/internal/media"

	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// MonitorTarget is the legacy idol-monitor target shape. It remains in the
// YAML for compatibility with the existing Python monitor.
type MonitorTarget struct {
	Name         string `json:"name"`
	XUsername    string `json:"x_username"`
	InsUsername  string `json:"ins_username"`
	YouTubeID    string `json:"youtube_id,omitempty"`
	ShowroomRoom string `json:"showroom_room,omitempty"`
	PersonID     string `json:"person_id,omitempty"`
	Enabled      bool   `json:"enabled"`
}

// PersonSourceBinding uses a stable internal binding ID and a stable source
// account/channel ID. Handle is only the runtime locator required by legacy
// monitors and may change without changing either stable ID.
type PersonSourceBinding struct {
	ID          string `json:"id"`
	SourceID    string `json:"source_id,omitempty"`
	Platform    string `json:"platform"`
	AccountID   string `json:"account_id"`
	Handle      string `json:"handle,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// Person is the canonical cross-platform identity stored in idol-monitor
// config.yaml. The legacy targets list is derived from this structure.
type Person struct {
	ID          string                `json:"id"`
	DisplayName string                `json:"display_name"`
	Aliases     []string              `json:"aliases,omitempty"`
	Enabled     bool                  `json:"enabled"`
	Bindings    []PersonSourceBinding `json:"bindings"`
	UpdatedAt   time.Time             `json:"updated_at"`
}

// SourcesTargetsConfig returns both the canonical people model and the legacy
// monitor view so callers can prove what the current monitor will consume.
type SourcesTargetsConfig struct {
	People    []Person        `json:"people"`
	Targets   []MonitorTarget `json:"targets"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// SourcesTargetsRequest accepts the new people model or the old targets model.
// When People is non-nil it is authoritative. Otherwise Targets is migrated to
// deterministic stable IDs and then persisted in both forms.
type SourcesTargetsRequest struct {
	People  []Person        `json:"people,omitempty"`
	Targets []MonitorTarget `json:"targets,omitempty"`
}

type SourcesTargetsStore struct {
	path string
	mu   *sync.Mutex
}

var ErrSourceBindingConflict = errors.New("source already belongs to another person")
var ErrSourcesTargetsRevision = errors.New("people revision changed")

var (
	sourcesTargetsRename = os.Rename
	sourcesTargetsRemove = os.Remove
)

func NewSourcesTargetsStore(path string) (*SourcesTargetsStore, error) {
	clean := filepath.Clean(path)
	if clean == "." || clean == "" {
		return nil, fmt.Errorf("sources targets config path is required")
	}
	return &SourcesTargetsStore{path: clean, mu: monitorConfigLock(clean)}, nil
}

func (s *SourcesTargetsStore) Read() (SourcesTargetsConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return SourcesTargetsConfig{}, err
	}
	return decodePeopleConfig(root, info.ModTime().UTC())
}

func (s *SourcesTargetsStore) People() ([]Person, error) {
	cfg, err := s.Read()
	if err != nil {
		return nil, err
	}
	return cfg.People, nil
}

func (s *SourcesTargetsStore) Person(id string) (Person, bool, error) {
	people, err := s.People()
	if err != nil {
		return Person{}, false, err
	}
	id = strings.TrimSpace(id)
	for _, person := range people {
		if person.ID == id {
			return clonePerson(person), true, nil
		}
	}
	return Person{}, false, nil
}

// PersonDisplayNameForSource returns a name only for one unambiguous enabled
// People/Binding match. Callers should fall back to the source account when
// the source has no canonical person binding.
func (s *SourcesTargetsStore) PersonDisplayNameForSource(platform, accountID string) string {
	people, err := s.People()
	if err != nil {
		return ""
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	accountID = strings.ToLower(strings.TrimSpace(accountID))
	name := ""
	for _, person := range people {
		if !person.Enabled {
			continue
		}
		for _, binding := range person.Bindings {
			if binding.Enabled && strings.EqualFold(strings.TrimSpace(binding.Platform), platform) && strings.EqualFold(strings.TrimSpace(binding.AccountID), accountID) {
				if name != "" && !strings.EqualFold(name, person.DisplayName) {
					return ""
				}
				name = strings.TrimSpace(person.DisplayName)
			}
		}
	}
	return name
}

func (s *SourcesTargetsStore) UpsertPerson(person Person) (Person, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return Person{}, err
	}
	cfg, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return Person{}, err
	}
	person, err = normalizePerson(person, time.Now().UTC())
	if err != nil {
		return Person{}, err
	}
	updated := false
	for index := range cfg.People {
		if cfg.People[index].ID == person.ID {
			cfg.People[index] = person
			updated = true
			break
		}
	}
	if !updated {
		cfg.People = append(cfg.People, person)
	}
	if _, err := s.writePeopleLocked(root, info, cfg.People); err != nil {
		return Person{}, err
	}
	return clonePerson(person), nil
}

func (s *SourcesTargetsStore) CreatePersonIfRevision(person Person, expected string, revision func([]Person) string) (Person, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return Person{}, err
	}
	cfg, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return Person{}, err
	}
	if revision == nil || revision(clonePeople(cfg.People)) != expected {
		return Person{}, ErrSourcesTargetsRevision
	}
	person, err = normalizePerson(person, time.Now().UTC())
	if err != nil {
		return Person{}, err
	}
	for _, current := range cfg.People {
		if current.ID == person.ID {
			return Person{}, fmt.Errorf("person %q already exists", person.ID)
		}
	}
	cfg.People = append(cfg.People, person)
	written, err := s.writePeopleLocked(root, info, cfg.People)
	if err != nil {
		return Person{}, err
	}
	for _, saved := range written.People {
		if saved.ID == person.ID {
			return saved, nil
		}
	}
	return Person{}, errors.New("saved person not found")
}

func (s *SourcesTargetsStore) RenamePersonIfRevision(id, name, expected string, revision func(Person) string) (Person, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return Person{}, err
	}
	cfg, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return Person{}, err
	}
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	index := -1
	for i := range cfg.People {
		if cfg.People[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return Person{}, fmt.Errorf("person %q not found", id)
	}
	if revision == nil || revision(clonePerson(cfg.People[index])) != expected {
		return Person{}, ErrSourcesTargetsRevision
	}
	cfg.People[index].DisplayName = name
	written, err := s.writePeopleLocked(root, info, cfg.People)
	if err != nil {
		return Person{}, err
	}
	for _, saved := range written.People {
		if saved.ID == id {
			return saved, nil
		}
	}
	return Person{}, errors.New("renamed person not found")
}

// BindSourceToPerson appends a verified catalog source to the canonical People
// YAML under one lock. It preserves unrelated bindings and is safe to retry.
// Catalog validation happens at the Dashboard boundary; this method owns the
// final cross-person conflict check before the atomic file replacement.
func (s *SourcesTargetsStore) BindSourceToPerson(personID, newPersonID, newPersonName string, binding PersonSourceBinding) (Person, bool, error) {
	return s.bindSourceToPerson(personID, newPersonID, newPersonName, binding, "", nil)
}

func (s *SourcesTargetsStore) BindSourceToPersonIfRevision(personID string, binding PersonSourceBinding, expected string, revision func(Person) string) (Person, bool, error) {
	return s.bindSourceToPerson(personID, "", "", binding, expected, revision)
}

func (s *SourcesTargetsStore) bindSourceToPerson(personID, newPersonID, newPersonName string, binding PersonSourceBinding, expected string, revision func(Person) string) (Person, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return Person{}, false, err
	}
	cfg, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return Person{}, false, err
	}
	personID, newPersonID, newPersonName = strings.TrimSpace(personID), strings.TrimSpace(newPersonID), strings.TrimSpace(newPersonName)
	if personID == "" {
		if !safeEntityID(newPersonID) || newPersonName == "" {
			return Person{}, false, fmt.Errorf("new person id and display name are required")
		}
		personID = newPersonID
	}
	platform := AccountPlatform(strings.ToLower(strings.TrimSpace(binding.Platform)))
	binding.Platform = string(platform)
	binding.AccountID = strings.TrimSpace(binding.AccountID)
	binding.SourceID = strings.TrimSpace(binding.SourceID)
	if !validSourcePlatform(binding.Platform) || binding.AccountID == "" {
		return Person{}, false, fmt.Errorf("invalid source account")
	}
	key := canonicalSourceOptionKey(platform, binding.AccountID)
	index, existingBinding := -1, -1
	exactBinding, legacyBindingCount, legacyBindingIndex := -1, 0, -1
	for i, person := range cfg.People {
		if person.ID == personID {
			index = i
			if newPersonName != "" && newPersonID == personID && person.DisplayName != newPersonName {
				return Person{}, false, fmt.Errorf("new person id already exists with a different name")
			}
		}
		for j, current := range person.Bindings {
			byAccount := canonicalSourceOptionKey(AccountPlatform(current.Platform), current.AccountID) == key
			bySource := binding.SourceID != "" && current.SourceID == binding.SourceID
			matches := bySource || byAccount
			if !matches {
				continue
			}
			if person.ID != personID {
				return Person{}, false, fmt.Errorf("%w: %s is bound to %s", ErrSourceBindingConflict, binding.AccountID, person.DisplayName)
			}
			if !byAccount || (binding.SourceID != "" && current.SourceID != "" && current.SourceID != binding.SourceID) {
				return Person{}, false, fmt.Errorf("%w: registry source identity conflicts with the saved binding", ErrSourceBindingConflict)
			}
			if bySource {
				exactBinding = j
			} else if current.SourceID == "" {
				legacyBindingCount++
				legacyBindingIndex = j
			}
		}
	}
	if revision != nil {
		if index < 0 || revision(clonePerson(cfg.People[index])) != expected {
			return Person{}, false, ErrSourcesTargetsRevision
		}
	}
	if exactBinding >= 0 {
		existingBinding = exactBinding
	} else if legacyBindingCount == 1 {
		existingBinding = legacyBindingIndex
	} else if legacyBindingCount > 1 {
		return Person{}, false, fmt.Errorf("%w: multiple unlinked bindings for the same source account", ErrSourceBindingConflict)
	}
	if index < 0 {
		if newPersonID == "" || newPersonName == "" || personID != newPersonID {
			return Person{}, false, fmt.Errorf("person %q not found", personID)
		}
		cfg.People = append(cfg.People, Person{ID: personID, DisplayName: newPersonName, Enabled: true})
		index = len(cfg.People) - 1
	}
	person := &cfg.People[index]
	if existingBinding >= 0 {
		current := &person.Bindings[existingBinding]
		if canonicalSourceOptionKey(AccountPlatform(current.Platform), current.AccountID) != key {
			return Person{}, false, fmt.Errorf("%w: registry source identity conflicts with the saved binding", ErrSourceBindingConflict)
		}
		if binding.SourceID == "" || current.SourceID == binding.SourceID {
			return clonePerson(*person), false, nil
		}
		if current.SourceID != "" {
			return Person{}, false, fmt.Errorf("%w: mismatched registry source for %s", ErrSourceBindingConflict, binding.AccountID)
		}
		current.SourceID = binding.SourceID
	} else {
		if !person.Enabled {
			return Person{}, false, fmt.Errorf("person %q is disabled", personID)
		}
		binding.ID = deterministicID("binding", personID, binding.Platform, binding.AccountID)
		binding.Enabled = true
		person.Bindings = append(person.Bindings, binding)
	}
	result, err := s.writePeopleLocked(root, info, cfg.People)
	if err != nil {
		return Person{}, false, err
	}
	for _, saved := range result.People {
		if saved.ID == personID {
			return saved, true, nil
		}
	}
	return Person{}, false, fmt.Errorf("saved person not found")
}

func (s *SourcesTargetsStore) DeletePerson(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return err
	}
	cfg, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	remaining := make([]Person, 0, len(cfg.People))
	found := false
	for _, person := range cfg.People {
		if person.ID == id {
			found = true
			continue
		}
		remaining = append(remaining, person)
	}
	if !found {
		return fmt.Errorf("person %q not found", id)
	}
	_, err = s.writePeopleLocked(root, info, remaining)
	return err
}

func (s *SourcesTargetsStore) Update(req SourcesTargetsRequest) (SourcesTargetsConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return SourcesTargetsConfig{}, err
	}
	people := req.People
	if people == nil {
		people = peopleFromLegacyTargets(req.Targets, time.Now().UTC())
	}
	return s.writePeopleLocked(root, info, people)
}

func (s *SourcesTargetsStore) writePeopleLocked(root map[string]interface{}, info os.FileInfo, people []Person) (SourcesTargetsConfig, error) {
	now := time.Now().UTC()
	normalized := make([]Person, 0, len(people))
	seenPeople := make(map[string]struct{}, len(people))
	seenBindings := make(map[string]struct{})
	seenSourceIDs := make(map[string]string)
	type ownedBinding struct {
		personID string
		binding  PersonSourceBinding
	}
	seenAccounts := make(map[string][]ownedBinding)
	previous, err := decodePeopleConfig(root, info.ModTime().UTC())
	if err != nil {
		return SourcesTargetsConfig{}, err
	}
	previousBindings := make(map[string]ownedBinding)
	for _, person := range previous.People {
		for _, binding := range person.Bindings {
			previousBindings[binding.ID] = ownedBinding{personID: person.ID, binding: binding}
		}
	}
	for _, person := range people {
		value, err := normalizePerson(person, now)
		if err != nil {
			return SourcesTargetsConfig{}, err
		}
		if _, exists := seenPeople[value.ID]; exists {
			return SourcesTargetsConfig{}, fmt.Errorf("duplicate person id: %s", value.ID)
		}
		seenPeople[value.ID] = struct{}{}
		for _, binding := range value.Bindings {
			if _, exists := seenBindings[binding.ID]; exists {
				return SourcesTargetsConfig{}, fmt.Errorf("duplicate source binding id: %s", binding.ID)
			}
			seenBindings[binding.ID] = struct{}{}
			accountKey := canonicalSourceOptionKey(AccountPlatform(binding.Platform), binding.AccountID)
			seenAccounts[accountKey] = append(seenAccounts[accountKey], ownedBinding{personID: value.ID, binding: binding})
			if sourceID := strings.TrimSpace(binding.SourceID); sourceID != "" {
				if owner, exists := seenSourceIDs[sourceID]; exists {
					return SourcesTargetsConfig{}, fmt.Errorf("source %s is already bound to person %s", sourceID, owner)
				}
				seenSourceIDs[sourceID] = value.ID
			}
		}
		normalized = append(normalized, value)
	}
	for _, candidates := range seenAccounts {
		if len(candidates) <= 1 {
			continue
		}
		one, two := candidates[0], candidates[1]
		sameHandle := strings.EqualFold(strings.TrimPrefix(one.binding.Handle, "@"), strings.TrimPrefix(two.binding.Handle, "@"))
		platform := AccountPlatform(one.binding.Platform)
		if !sameHandle && (platform == PlatformInstagram || platform == PlatformX) {
			first, _, firstErr := normalizeSocialIdentity(platform, one.binding.Handle)
			second, _, secondErr := normalizeSocialIdentity(platform, two.binding.Handle)
			sameHandle = firstErr == nil && secondErr == nil && strings.EqualFold(first, second) && strings.EqualFold(first, strings.TrimPrefix(one.binding.AccountID, "@"))
		}
		legacyShadow := len(candidates) == 2 && one.personID == two.personID &&
			one.binding.Enabled == two.binding.Enabled &&
			sameHandle &&
			(one.binding.SourceID == "") != (two.binding.SourceID == "")
		for _, candidate := range candidates {
			old, found := previousBindings[candidate.binding.ID]
			if !found || old.personID != candidate.personID || old.binding.Platform != candidate.binding.Platform ||
				old.binding.AccountID != candidate.binding.AccountID || old.binding.SourceID != candidate.binding.SourceID ||
				old.binding.Handle != candidate.binding.Handle || old.binding.Enabled != candidate.binding.Enabled {
				legacyShadow = false
			}
		}
		if !legacyShadow {
			return SourcesTargetsConfig{}, fmt.Errorf("source %s/%s is already bound to person %s", two.binding.Platform, two.binding.AccountID, one.personID)
		}
	}
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].DisplayName == normalized[j].DisplayName {
			return normalized[i].ID < normalized[j].ID
		}
		return normalized[i].DisplayName < normalized[j].DisplayName
	})

	root["people"] = encodePeople(normalized)
	targets := legacyTargetsFromPeople(normalized)
	root["targets"] = encodeLegacyTargets(targets)

	out, err := yaml.Marshal(root)
	if err != nil {
		return SourcesTargetsConfig{}, fmt.Errorf("marshal yaml: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".idol-config-*.tmp")
	if err != nil {
		return SourcesTargetsConfig{}, fmt.Errorf("temp file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return SourcesTargetsConfig{}, err
	}
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return SourcesTargetsConfig{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return SourcesTargetsConfig{}, err
	}
	if err := tmp.Close(); err != nil {
		return SourcesTargetsConfig{}, err
	}
	if err := sourcesTargetsRename(name, s.path); err != nil {
		backupFile, backupErr := os.CreateTemp(filepath.Dir(s.path), filepath.Base(s.path)+".source-target-backup-*")
		if backupErr != nil {
			return SourcesTargetsConfig{}, err
		}
		backup := backupFile.Name()
		if closeErr := backupFile.Close(); closeErr != nil {
			_ = sourcesTargetsRemove(backup)
			return SourcesTargetsConfig{}, closeErr
		}
		if removeErr := sourcesTargetsRemove(backup); removeErr != nil {
			return SourcesTargetsConfig{}, fmt.Errorf("prepare source-target backup: %w", removeErr)
		}
		if moveErr := sourcesTargetsRename(s.path, backup); moveErr != nil {
			return SourcesTargetsConfig{}, err
		}
		if moveErr := sourcesTargetsRename(name, s.path); moveErr != nil {
			if restoreErr := sourcesTargetsRename(backup, s.path); restoreErr != nil {
				return SourcesTargetsConfig{}, fmt.Errorf("replace sources targets: %w; recovery backup preserved at %s (restore failed: %v)", moveErr, backup, restoreErr)
			}
			return SourcesTargetsConfig{}, moveErr
		}
		if removeErr := sourcesTargetsRemove(backup); removeErr != nil {
			return SourcesTargetsConfig{}, fmt.Errorf("sources targets replaced but backup cleanup failed (backup preserved at %s): %w", backup, removeErr)
		}
	}
	return SourcesTargetsConfig{People: clonePeople(normalized), Targets: targets, UpdatedAt: now}, nil
}

func (s *SourcesTargetsStore) readRawLocked() (map[string]interface{}, os.FileInfo, error) {
	info, err := os.Stat(s.path)
	if os.IsNotExist(err) {
		pattern := s.path + ".source-target-backup-*"
		backups, _ := filepath.Glob(pattern)
		if len(backups) == 1 {
			if recoverErr := sourcesTargetsRename(backups[0], s.path); recoverErr == nil {
				info, err = os.Stat(s.path)
			}
		}
	}
	if err != nil {
		return nil, nil, err
	}
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return nil, nil, err
	}
	var root map[string]interface{}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, nil, err
	}
	if root == nil {
		root = map[string]interface{}{}
	}
	return root, info, nil
}

func decodePeopleConfig(root map[string]interface{}, updatedAt time.Time) (SourcesTargetsConfig, error) {
	targets := decodeLegacyTargets(root["targets"])
	people, err := decodePeople(root["people"], updatedAt)
	if err != nil {
		return SourcesTargetsConfig{}, err
	}
	if len(people) == 0 && len(targets) > 0 {
		people = peopleFromLegacyTargets(targets, updatedAt)
	}
	if len(targets) == 0 {
		targets = legacyTargetsFromPeople(people)
	}
	return SourcesTargetsConfig{People: clonePeople(people), Targets: targets, UpdatedAt: updatedAt}, nil
}

func decodePeople(raw interface{}, updatedAt time.Time) ([]Person, error) {
	items, _ := raw.([]interface{})
	people := make([]Person, 0, len(items))
	for _, item := range items {
		value, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		person := Person{
			ID:          asString2(value["id"]),
			DisplayName: asString2(value["display_name"]),
			Enabled:     boolDefault(value["enabled"], true),
			Aliases:     stringSlice(value["aliases"]),
			UpdatedAt:   updatedAt,
		}
		if rawBindings, ok := value["bindings"].([]interface{}); ok {
			for _, rawBinding := range rawBindings {
				bindingMap, ok := rawBinding.(map[string]interface{})
				if !ok {
					continue
				}
				person.Bindings = append(person.Bindings, PersonSourceBinding{
					ID:          asString2(bindingMap["id"]),
					SourceID:    asString2(bindingMap["source_id"]),
					Platform:    strings.ToLower(asString2(bindingMap["platform"])),
					AccountID:   asString2(bindingMap["account_id"]),
					Handle:      asString2(bindingMap["handle"]),
					DisplayName: asString2(bindingMap["display_name"]),
					Enabled:     boolDefault(bindingMap["enabled"], true),
				})
			}
		}
		normalized, err := normalizePerson(person, updatedAt)
		if err != nil {
			return nil, err
		}
		people = append(people, normalized)
	}
	return people, nil
}

func decodeLegacyTargets(raw interface{}) []MonitorTarget {
	items, _ := raw.([]interface{})
	targets := make([]MonitorTarget, 0, len(items))
	for _, item := range items {
		value, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		name := strings.TrimSpace(asString2(value["name"]))
		if name == "" {
			continue
		}
		targets = append(targets, MonitorTarget{
			Name:         name,
			XUsername:    strings.TrimSpace(asString2(value["x_username"])),
			InsUsername:  strings.TrimSpace(asString2(value["ins_username"])),
			YouTubeID:    strings.TrimSpace(asString2(value["youtube_id"])),
			ShowroomRoom: strings.TrimSpace(asString2(value["showroom_room"])),
			PersonID:     strings.TrimSpace(asString2(value["person_id"])),
			Enabled:      boolDefault(value["enabled"], true),
		})
	}
	return targets
}

func peopleFromLegacyTargets(targets []MonitorTarget, updatedAt time.Time) []Person {
	people := make([]Person, 0, len(targets))
	for _, target := range targets {
		name := strings.TrimSpace(target.Name)
		if name == "" {
			continue
		}
		personID := strings.TrimSpace(target.PersonID)
		if personID == "" {
			personID = deterministicID("person", name, target.XUsername, target.InsUsername, target.YouTubeID, target.ShowroomRoom)
		}
		person := Person{ID: personID, DisplayName: name, Enabled: target.Enabled, UpdatedAt: updatedAt}
		if !target.Enabled && target.PersonID == "" {
			// Old targets had no enabled field. A zero bool therefore means enabled.
			person.Enabled = true
		}
		appendBinding := func(platform, accountID, handle string) {
			accountID = strings.TrimSpace(accountID)
			handle = strings.TrimSpace(handle)
			if accountID == "" {
				accountID = handle
			}
			if accountID == "" {
				return
			}
			person.Bindings = append(person.Bindings, PersonSourceBinding{
				ID:        deterministicID("binding", personID, platform, accountID),
				Platform:  platform,
				AccountID: accountID,
				Handle:    handle,
				Enabled:   true,
			})
		}
		appendBinding("x", target.XUsername, target.XUsername)
		appendBinding("instagram", target.InsUsername, target.InsUsername)
		appendBinding("youtube", target.YouTubeID, target.YouTubeID)
		appendBinding("showroom", target.ShowroomRoom, target.ShowroomRoom)
		people = append(people, person)
	}
	return people
}

func legacyTargetsFromPeople(people []Person) []MonitorTarget {
	targets := make([]MonitorTarget, 0, len(people))
	for _, person := range people {
		if !person.Enabled {
			// The legacy monitor may not understand the canonical enabled flag.
			// Omitting disabled people from its active targets is the safe runtime gate.
			continue
		}
		target := MonitorTarget{Name: person.DisplayName, PersonID: person.ID, Enabled: true}
		for _, binding := range person.Bindings {
			if !binding.Enabled {
				continue
			}
			locator := strings.TrimSpace(binding.Handle)
			if locator == "" {
				locator = strings.TrimSpace(binding.AccountID)
			}
			switch binding.Platform {
			case "x":
				if target.XUsername == "" {
					target.XUsername = locator
				}
			case "instagram":
				if target.InsUsername == "" {
					target.InsUsername = locator
				}
			case "youtube":
				if target.YouTubeID == "" {
					target.YouTubeID = locator
				}
			case "showroom":
				if target.ShowroomRoom == "" {
					target.ShowroomRoom = locator
				}
			}
		}
		targets = append(targets, target)
	}
	return targets
}

func encodePeople(people []Person) []interface{} {
	out := make([]interface{}, 0, len(people))
	for _, person := range people {
		bindings := make([]interface{}, 0, len(person.Bindings))
		for _, binding := range person.Bindings {
			entry := map[string]interface{}{
				"id":         binding.ID,
				"platform":   binding.Platform,
				"account_id": binding.AccountID,
				"enabled":    binding.Enabled,
			}
			if binding.SourceID != "" {
				entry["source_id"] = binding.SourceID
			}
			if binding.Handle != "" {
				entry["handle"] = binding.Handle
			}
			if binding.DisplayName != "" {
				entry["display_name"] = binding.DisplayName
			}
			bindings = append(bindings, entry)
		}
		entry := map[string]interface{}{
			"id":           person.ID,
			"display_name": person.DisplayName,
			"enabled":      person.Enabled,
			"bindings":     bindings,
		}
		if len(person.Aliases) > 0 {
			entry["aliases"] = append([]string(nil), person.Aliases...)
		}
		out = append(out, entry)
	}
	return out
}

func encodeLegacyTargets(targets []MonitorTarget) []interface{} {
	out := make([]interface{}, 0, len(targets))
	for _, target := range targets {
		entry := map[string]interface{}{
			"name":      target.Name,
			"person_id": target.PersonID,
			"enabled":   target.Enabled,
		}
		if target.XUsername != "" {
			entry["x_username"] = target.XUsername
		}
		if target.InsUsername != "" {
			entry["ins_username"] = target.InsUsername
		}
		if target.YouTubeID != "" {
			entry["youtube_id"] = target.YouTubeID
		}
		if target.ShowroomRoom != "" {
			entry["showroom_room"] = target.ShowroomRoom
		}
		out = append(out, entry)
	}
	return out
}

func normalizePerson(person Person, updatedAt time.Time) (Person, error) {
	person.ID = strings.TrimSpace(person.ID)
	person.DisplayName = strings.TrimSpace(person.DisplayName)
	if !safeEntityID(person.ID) || person.DisplayName == "" {
		return Person{}, fmt.Errorf("person id and display name are required")
	}
	person.Aliases = uniqueTrimmed(person.Aliases)
	seen := make(map[string]struct{}, len(person.Bindings))
	bindings := make([]PersonSourceBinding, 0, len(person.Bindings))
	for _, binding := range person.Bindings {
		binding.ID = strings.TrimSpace(binding.ID)
		binding.Platform = strings.ToLower(strings.TrimSpace(binding.Platform))
		binding.AccountID = strings.TrimSpace(binding.AccountID)
		binding.Handle = strings.TrimSpace(binding.Handle)
		binding.DisplayName = strings.TrimSpace(binding.DisplayName)
		if binding.ID == "" {
			binding.ID = deterministicID("binding", person.ID, binding.Platform, binding.AccountID, binding.Handle)
		}
		if !safeEntityID(binding.ID) || !validSourcePlatform(binding.Platform) || binding.AccountID == "" {
			return Person{}, fmt.Errorf("invalid source binding for person %q", person.ID)
		}
		if _, exists := seen[binding.ID]; exists {
			return Person{}, fmt.Errorf("duplicate source binding id %q for person %q", binding.ID, person.ID)
		}
		seen[binding.ID] = struct{}{}
		bindings = append(bindings, binding)
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].Platform == bindings[j].Platform {
			return bindings[i].ID < bindings[j].ID
		}
		return bindings[i].Platform < bindings[j].Platform
	})
	person.Bindings = bindings
	person.UpdatedAt = updatedAt.UTC()
	return person, nil
}

func validSourcePlatform(value string) bool {
	switch value {
	case "x", "instagram", "youtube", "showroom", "streamlink", "melink", "joylink", "tiktok", "tiktoklive":
		return true
	default:
		return false
	}
}

func safeEntityID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return true
}

func deterministicID(prefix string, values ...string) string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, strings.ToLower(strings.TrimSpace(value)))
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\x00")))
	return fmt.Sprintf("%s-%x", prefix, sum[:8])
}

func stringSlice(value interface{}) []string {
	items, _ := value.([]interface{})
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(asString2(item)); text != "" {
			out = append(out, text)
		}
	}
	return uniqueTrimmed(out)
}

func uniqueTrimmed(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, value)
	}
	return out
}

func clonePeople(values []Person) []Person {
	out := make([]Person, 0, len(values))
	for _, person := range values {
		out = append(out, clonePerson(person))
	}
	return out
}

func clonePerson(person Person) Person {
	person.Aliases = append([]string(nil), person.Aliases...)
	person.Bindings = append([]PersonSourceBinding(nil), person.Bindings...)
	return person
}

func asString2(v interface{}) string {
	switch tv := v.(type) {
	case string:
		return tv
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", tv)
	}
}

// Package ops includes adapters that project dashboard delivery rules into the
// configuration files read by existing Showroom, Bilibili and AcFun workers.
package ops

import (
	"gotobot/internal/media"

	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
	"gotobot/internal/delivery"
)

// ShowroomDeliveryConfigStore synchronizes the panel's Showroom delivery rule
// into the files consumed by the real recorder uploaders. It never exposes or
// changes credential fields.
type ShowroomDeliveryConfigStore struct {
	showroomConfigPath string
	biliupConfigPath   string
	acfunRulesPath     string
	mu                 sync.Mutex
	writeFile          func(string, []byte, os.FileMode) error
}

// NewShowroomDeliveryConfigStore binds the three existing uploader config
// files. Empty paths are allowed for consumers that are not installed, but at
// least one real runtime file must be configured.
func NewShowroomDeliveryConfigStore(showroomConfigPath, biliupConfigPath, acfunRulesPath string) (*ShowroomDeliveryConfigStore, error) {
	store := &ShowroomDeliveryConfigStore{
		showroomConfigPath: cleanOptionalPath(showroomConfigPath),
		biliupConfigPath:   cleanOptionalPath(biliupConfigPath),
		acfunRulesPath:     cleanOptionalPath(acfunRulesPath),
	}
	if store.showroomConfigPath == "" && store.biliupConfigPath == "" && store.acfunRulesPath == "" {
		return nil, fmt.Errorf("at least one Showroom delivery config path is required")
	}
	return store, nil
}

func cleanOptionalPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// BilibiliBackend mirrors Python BiliupConfig.from_mapping: an omitted backend
// means legacy, while unreadable or invalid configuration fails closed.
func (s *ShowroomDeliveryConfigStore) BilibiliBackend() (string, error) {
	if s == nil || s.showroomConfigPath == "" {
		return "", fmt.Errorf("Showroom Bilibili backend is unavailable: config path is not configured")
	}
	raw, err := media.ReadBoundedFile(s.showroomConfigPath, media.MaxMetadataFileBytes)
	if err != nil {
		return "", fmt.Errorf("Showroom Bilibili backend is unavailable: %w", err)
	}
	return showroomBilibiliBackend(raw)
}

func showroomBilibiliBackend(raw []byte) (string, error) {
	var root map[string]interface{}
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return "", fmt.Errorf("Showroom Bilibili backend is unavailable: invalid config.json")
	}
	bili, ok := root["biliup"].(map[string]interface{})
	if !ok && root["biliup"] != nil {
		return "", fmt.Errorf("Showroom Bilibili backend is unavailable: invalid biliup config")
	}
	backend := "legacy"
	if value, exists := bili["backend"]; exists {
		var valid bool
		backend, valid = value.(string)
		if !valid || (backend != "legacy" && backend != "gotobot") {
			return "", fmt.Errorf("Showroom Bilibili backend is unavailable: unknown backend %q", value)
		}
	}
	return backend, nil
}

func normalizeShowroomBilibiliRule(rule RoomDeliveryRule, backend string) (RoomDeliveryRule, error) {
	if backend == "legacy" {
		line := strings.ToLower(strings.TrimSpace(rule.BilibiliLine))
		if line == "auto" {
			line = ""
		}
		if !legacyBilibiliLineSupported(line) {
			return RoomDeliveryRule{}, fmt.Errorf("legacy Bilibili backend does not support upload line %q", rule.BilibiliLine)
		}
		rule.BilibiliLine = line
		submit := strings.ToLower(strings.TrimSpace(rule.BilibiliSubmit))
		if submit != "" && submit != "web" {
			return RoomDeliveryRule{}, fmt.Errorf("legacy Bilibili backend supports only web submission")
		}
		rule.BilibiliSubmit = submit
	}
	return rule, nil
}

func legacyBilibiliLineSupported(line string) bool {
	switch line {
	case "", "bda", "bda2", "bldsa", "tx", "txa":
		return true
	default:
		return false
	}
}

func legacyBilibiliLineOptions() []biliupOptionChoice {
	return []biliupOptionChoice{{Value: "", Label: "自动选择线路"}, {Value: "bda", Label: "bda"}, {Value: "bda2", Label: "bda2（百度云）"}, {Value: "bldsa", Label: "bldsa（B站自建）"}, {Value: "tx", Label: "tx（腾讯云）"}, {Value: "txa", Label: "txa"}}
}

func legacyBilibiliSubmitOptions() []biliupOptionChoice {
	return []biliupOptionChoice{{Value: "", Label: "默认接口（Web 投稿）"}, {Value: "web", Label: "web（Web 投稿接口）"}}
}

func (s *ShowroomDeliveryConfigStore) NormalizeRuleBackend(rule RoomDeliveryRule) (RoomDeliveryRule, error) {
	if normalizeDeliverySourcePlatform(rule.SourcePlatform) != PlatformShowroom {
		return rule, nil
	}
	backend, err := s.BilibiliBackend()
	if err != nil {
		return RoomDeliveryRule{}, err
	}
	return normalizeShowroomBilibiliRule(rule, backend)
}

// ApplyRule writes all configured consumers as one best-effort transaction.
// If any write fails, files already replaced in this call are restored.
func (s *ShowroomDeliveryConfigStore) ApplyRule(rule RoomDeliveryRule) error {
	if s == nil || normalizeDeliverySourcePlatform(rule.SourcePlatform) != PlatformShowroom {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	type prepared struct {
		path string
		old  []byte
		mode os.FileMode
		new  []byte
	}
	var changes []prepared
	backendSnapshot := ""
	prepare := func(path string, transform func([]byte) ([]byte, error)) error {
		if path == "" {
			return nil
		}
		old, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		updated, err := transform(old)
		if err != nil {
			return err
		}
		changes = append(changes, prepared{path: path, old: old, mode: info.Mode().Perm(), new: updated})
		return nil
	}
	if err := prepare(s.showroomConfigPath, func(raw []byte) ([]byte, error) {
		var err error
		backendSnapshot, err = showroomBilibiliBackend(raw)
		if err != nil {
			return nil, err
		}
		if rule.SourcePlatform == PlatformShowroom {
			rule, err = normalizeShowroomBilibiliRule(rule, backendSnapshot)
			if err != nil {
				return nil, err
			}
		}
		return updateShowroomDeliveryJSON(raw, rule, s.biliupConfigPath)
	}); err != nil {
		return fmt.Errorf("prepare Showroom config: %w", err)
	}
	if err := prepare(s.biliupConfigPath, func(raw []byte) ([]byte, error) {
		return updateBiliupYAMLForBackend(raw, rule, backendSnapshot)
	}); err != nil {
		return fmt.Errorf("prepare Bilibili config: %w", err)
	}
	if err := prepare(s.acfunRulesPath, func(raw []byte) ([]byte, error) {
		return updateAcfunRulesJSON(raw, rule)
	}); err != nil {
		return fmt.Errorf("prepare AcFun rules: %w", err)
	}

	writeFile := s.writeFile
	if writeFile == nil {
		writeFile = atomicWriteMode
	}
	written := make([]prepared, 0, len(changes))
	for _, change := range changes {
		if err := writeFile(change.path, change.new, change.mode); err != nil {
			for index := len(written) - 1; index >= 0; index-- {
				_ = writeFile(written[index].path, written[index].old, written[index].mode)
			}
			return fmt.Errorf("write %s: %w", change.path, err)
		}
		written = append(written, change)
	}
	return nil
}

func updateShowroomDeliveryJSON(raw []byte, rule RoomDeliveryRule, biliupConfigPath string) ([]byte, error) {
	var root map[string]interface{}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]interface{}{}
	}
	updateRooms := func(key string, enabled bool) {
		block, _ := root[key].(map[string]interface{})
		if block == nil {
			block = map[string]interface{}{}
		}
		rooms := interfaceStringSlice(block["rooms"])
		rooms = setStringMembership(rooms, rule.RoomKey, enabled)
		block["rooms"] = rooms
		root[key] = block
	}
	updateRooms("biliup", rule.BilibiliEnabled)
	if biliupConfigPath != "" {
		rulesFile, err := filepath.Abs(biliupConfigPath)
		if err != nil {
			return nil, err
		}
		mapValue(root["biliup"])["rules_file"] = rulesFile
	}
	updateRooms("acfun", rule.AcfunEnabled)
	return json.MarshalIndent(root, "", "  ")
}

func updateBiliupYAML(raw []byte, rule RoomDeliveryRule) ([]byte, error) {
	return updateBiliupYAMLForBackend(raw, rule, "gotobot")
}

func updateBiliupYAMLForBackend(raw []byte, rule RoomDeliveryRule, backend string) ([]byte, error) {
	if backend != "legacy" && backend != "gotobot" {
		return nil, fmt.Errorf("Showroom Bilibili backend is unavailable")
	}
	if backend == "legacy" {
		var err error
		rule, err = normalizeShowroomBilibiliRule(rule, backend)
		if err != nil {
			return nil, err
		}
	}
	line := strings.ToLower(strings.TrimSpace(rule.BilibiliLine))
	submit := strings.ToLower(strings.TrimSpace(rule.BilibiliSubmit))
	dynamic := strings.TrimSpace(rule.BilibiliDynamic)
	if rule.BilibiliPartition < 0 {
		return nil, fmt.Errorf("invalid Bilibili partition %d", rule.BilibiliPartition)
	}
	if rule.BilibiliCopyright != 0 && rule.BilibiliCopyright != 1 && rule.BilibiliCopyright != 2 {
		return nil, fmt.Errorf("invalid Bilibili copyright %d", rule.BilibiliCopyright)
	}
	if rule.BilibiliDTime != 0 && (rule.BilibiliDTime < delivery.BilibiliMinDelaySeconds || rule.BilibiliDTime > delivery.BilibiliMaxDelaySeconds) {
		return nil, fmt.Errorf("Bilibili dtime must be 0 or between %d and %d seconds", delivery.BilibiliMinDelaySeconds, delivery.BilibiliMaxDelaySeconds)
	}
	if !delivery.ValidBilibiliLine(line) {
		return nil, fmt.Errorf("unsupported Bilibili upload line %q", rule.BilibiliLine)
	}
	if !delivery.ValidBilibiliSubmit(submit) {
		return nil, fmt.Errorf("unsupported Bilibili submit mode %q", rule.BilibiliSubmit)
	}

	var root map[string]interface{}
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]interface{}{}
	}
	streamers := mapValue(root["streamers"])
	entry := mapValue(streamers[rule.RoomKey])
	legacy, hasLegacy := entry["dtime"]
	_, hasDelay := entry["delay_seconds"]
	marker, hasMarker := entry["dtime_source"]
	if hasMarker && marker != "showroom-v0.2.3-relative" {
		return nil, fmt.Errorf("unknown legacy Bilibili dtime provenance marker for %s", rule.RoomKey)
	}
	if hasMarker && (!hasLegacy || legacy == nil) {
		return nil, fmt.Errorf("Bilibili dtime_source marker for %s requires dtime", rule.RoomKey)
	}
	if hasLegacy && hasDelay {
		return nil, fmt.Errorf("ambiguous Bilibili rule for %s has both dtime and delay_seconds; resolve locally before saving", rule.RoomKey)
	}
	if hasLegacy {
		legacySeconds, ok := yamlInteger(legacy)
		if !ok {
			return nil, fmt.Errorf("malformed legacy Bilibili dtime for %s; resolve locally before saving", rule.RoomKey)
		}
		if legacySeconds == 0 && hasMarker {
			return nil, fmt.Errorf("Bilibili dtime_source marker for %s requires a nonzero relative dtime", rule.RoomKey)
		}
		if legacySeconds != 0 && marker != "showroom-v0.2.3-relative" {
			return nil, fmt.Errorf("ambiguous legacy Bilibili dtime for %s; verify the source, mark v0.2.3 relative seconds, and select the same delay before saving", rule.RoomKey)
		}
		if legacySeconds != 0 && legacySeconds != rule.BilibiliDTime {
			return nil, fmt.Errorf("marked legacy Bilibili dtime for %s must be a valid relative delay matching the selected delay_seconds", rule.RoomKey)
		}
	}
	delete(entry, "dtime_source")
	if rule.BilibiliAccountID != "" {
		users := mapValue(root["users"])
		if _, exists := users[rule.BilibiliAccountID]; exists {
			entry["user"] = rule.BilibiliAccountID
		}
	}
	if _, exists := entry["filepath"]; !exists {
		entry["filepath"] = []interface{}{fmt.Sprintf("videos/*%s*.mp4", rule.RoomKey)}
	}
	if rule.TitleTemplate != "" {
		entry["title"] = rule.TitleTemplate
	}
	if len(rule.Tags) > 0 {
		entry["tags"] = append([]string(nil), rule.Tags...)
	}
	if rule.Description != "" {
		entry["desc"] = rule.Description
	}
	if rule.BilibiliPartition > 0 {
		entry["tid"] = rule.BilibiliPartition
	} else {
		delete(entry, "tid")
	}
	if rule.BilibiliCopyright > 0 {
		entry["copyright"] = rule.BilibiliCopyright
	} else {
		delete(entry, "copyright")
	}
	// Never persist relative delay into biliup's absolute Unix timestamp `dtime`
	// field; store relative delay separately and resolve on actual upload clock.
	delete(entry, "dtime")
	if rule.BilibiliDTime > 0 {
		entry["delay_seconds"] = rule.BilibiliDTime
	} else {
		delete(entry, "delay_seconds")
	}
	if line != "" {
		entry["line"] = line
	} else {
		delete(entry, "line")
	}
	if submit != "" {
		entry["submit"] = submit
	} else {
		delete(entry, "submit")
	}
	if dynamic != "" {
		entry["dynamic"] = dynamic
	} else {
		delete(entry, "dynamic")
	}
	if rule.BilibiliNoReprint {
		entry["no_reprint"] = 1
	} else {
		delete(entry, "no_reprint")
	}
	if _, exists := entry["source"]; !exists {
		entry["source"] = "https://www.showroom-live.com/r/" + rule.RoomKey
	}
	streamers[rule.RoomKey] = entry
	root["streamers"] = streamers
	return yaml.Marshal(root)
}

func yamlInteger(value interface{}) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), int64(int(number)) == number
	case uint64:
		return int(number), uint64(int(number)) == number
	default:
		return 0, false
	}
}

func updateAcfunRulesJSON(raw []byte, rule RoomDeliveryRule) ([]byte, error) {
	var root map[string]map[string]interface{}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]map[string]interface{}{}
	}
	entry := root[rule.RoomKey]
	if entry == nil {
		entry = map[string]interface{}{}
	}
	if rule.TitleTemplate != "" {
		entry["title_tpl"] = rule.TitleTemplate
	}
	if len(rule.Tags) > 0 {
		entry["tags"] = append([]string(nil), rule.Tags...)
	}
	if rule.Description != "" {
		entry["desc"] = rule.Description
	}
	if _, exists := entry["source"]; !exists {
		entry["source"] = "https://www.showroom-live.com/r/" + rule.RoomKey
	}
	root[rule.RoomKey] = entry
	return json.MarshalIndent(root, "", "  ")
}

func interfaceStringSlice(value interface{}) []string {
	var out []string
	switch typed := value.(type) {
	case []interface{}:
		for _, item := range typed {
			if text := strings.TrimSpace(asString(item)); text != "" {
				out = append(out, text)
			}
		}
	case []string:
		out = append(out, typed...)
	}
	return uniqueTrimmed(out)
}

func setStringMembership(values []string, value string, enabled bool) []string {
	value = strings.TrimSpace(value)
	out := make([]string, 0, len(values)+1)
	found := false
	for _, item := range values {
		if strings.EqualFold(item, value) {
			found = true
			if !enabled {
				continue
			}
		}
		out = append(out, item)
	}
	if enabled && !found && value != "" {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func atomicWriteMode(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".panel-sync-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err == nil {
		err = tmp.Close()
	} else {
		_ = tmp.Close()
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

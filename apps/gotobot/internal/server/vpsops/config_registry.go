package vpsops

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type ParamKind string

const (
	KindInt       ParamKind = "int"
	KindInt64     ParamKind = "int64"
	KindBool      ParamKind = "bool"
	KindDuration  ParamKind = "duration"
	KindString    ParamKind = "string"
	KindStringMap ParamKind = "string_map"
)

type ParamSpec struct {
	Key             string    `json:"key"`
	Group           string    `json:"group"`
	Kind            ParamKind `json:"kind"`
	RequiresRestart bool      `json:"requires_restart"`
	Min             *int64    `json:"min,omitempty"`
	Max             *int64    `json:"max,omitempty"`
	AllowedValues   []string  `json:"allowed_values,omitempty"`
}

func i64(v int64) *int64 { return &v }

// ConfigAllowlist maps all 5 groups of tunable GotoBot YAML keys from
// apps/gotobot/internal/config/config.go.
var ConfigAllowlist = map[string]ParamSpec{
	// 1. Queue & retry
	"queue_capacity":           {Key: "queue_capacity", Group: "queue_retry", Kind: KindInt, RequiresRestart: true, Min: i64(1), Max: i64(10000)},
	"queue_concurrency":        {Key: "queue_concurrency", Group: "queue_retry", Kind: KindInt, RequiresRestart: true, Min: i64(1), Max: i64(64)},
	"queue_dispatch_interval":  {Key: "queue_dispatch_interval", Group: "queue_retry", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(time.Second))},
	"max_download_retries":     {Key: "max_download_retries", Group: "queue_retry", Kind: KindInt, RequiresRestart: true, Min: i64(0), Max: i64(20)},
	"retry_delay":              {Key: "retry_delay", Group: "queue_retry", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(time.Second))},
	"flood_wait_retries":       {Key: "flood_wait_retries", Group: "queue_retry", Kind: KindInt, RequiresRestart: true, Min: i64(0), Max: i64(20)},
	"flood_wait_max_delay":     {Key: "flood_wait_max_delay", Group: "queue_retry", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(time.Second))},
	"command_timeout":          {Key: "command_timeout", Group: "queue_retry", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(5 * time.Second))},
	"delivery_command_timeout": {Key: "delivery_command_timeout", Group: "queue_retry", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(5 * time.Second))},
	"max_upload_size_mb":       {Key: "max_upload_size_mb", Group: "queue_retry", Kind: KindInt64, RequiresRestart: true, Min: i64(1), Max: i64(16384)},
	"protect_content":          {Key: "protect_content", Group: "queue_retry", Kind: KindBool, RequiresRestart: true},

	// 2. Cleanup & ledger retention
	"failed_artifact_retention": {Key: "failed_artifact_retention", Group: "cleanup_retention", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},
	"task_ledger_retention":     {Key: "task_ledger_retention", Group: "cleanup_retention", Kind: KindDuration, RequiresRestart: true, Min: i64(-1)},
	"task_ledger_max_records":   {Key: "task_ledger_max_records", Group: "cleanup_retention", Kind: KindInt, RequiresRestart: true, Min: i64(-1), Max: i64(500000)},
	"max_recent_tasks":          {Key: "max_recent_tasks", Group: "cleanup_retention", Kind: KindInt, RequiresRestart: true, Min: i64(10), Max: i64(10000)},

	// 3. Notifications & alerts
	"notification_min_interval":   {Key: "notification_min_interval", Group: "notifications", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(time.Second))},
	"notification_alert_cooldown": {Key: "notification_alert_cooldown", Group: "notifications", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},

	// 4. Collector & rate-limit
	"collector_poll_interval":               {Key: "collector_poll_interval", Group: "collector", Kind: KindDuration, RequiresRestart: true, Min: i64(int64(5 * time.Second))},
	"collector_request_min_interval":        {Key: "collector_request_min_interval", Group: "collector", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},
	"collector_jitter":                      {Key: "collector_jitter", Group: "collector", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},
	"collector_max_media_bytes":             {Key: "collector_max_media_bytes", Group: "collector", Kind: KindInt64, RequiresRestart: true, Min: i64(1024 * 1024)},
	"instagram_request_sleep_min":           {Key: "instagram_request_sleep_min", Group: "collector", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},
	"instagram_request_sleep_max":           {Key: "instagram_request_sleep_max", Group: "collector", Kind: KindDuration, RequiresRestart: true, Min: i64(0)},
	"collector_translation_model":           {Key: "collector_translation_model", Group: "collector", Kind: KindString, RequiresRestart: true},
	"collector_translation_target_language": {Key: "collector_translation_target_language", Group: "collector", Kind: KindString, RequiresRestart: true},

	// 5. Upload & recording
	"biliup_default_tid":            {Key: "biliup_default_tid", Group: "upload_recording", Kind: KindInt, RequiresRestart: true, Min: i64(1)},
	"acfun_default_channel":         {Key: "acfun_default_channel", Group: "upload_recording", Kind: KindInt, RequiresRestart: true, Min: i64(1)},
	"showroom_bilibili_via_gotobot": {Key: "showroom_bilibili_via_gotobot", Group: "upload_recording", Kind: KindBool, RequiresRestart: true},
	"showroom_openlist_via_gotobot": {Key: "showroom_openlist_via_gotobot", Group: "upload_recording", Kind: KindBool, RequiresRestart: true},
	"showroom_room_names":           {Key: "showroom_room_names", Group: "upload_recording", Kind: KindStringMap, RequiresRestart: true},
	"streamlink_recording_owner":    {Key: "streamlink_recording_owner", Group: "upload_recording", Kind: KindString, RequiresRestart: true, AllowedValues: []string{"", "python", "gotobot", "external"}},
	"showroom_recording_owner":      {Key: "showroom_recording_owner", Group: "upload_recording", Kind: KindString, RequiresRestart: true, AllowedValues: []string{"", "python", "gotobot", "external"}},
}

var reCollectorSourceField = regexp.MustCompile(`^collector_sources\[([0-9]+)\]\.(enabled|manual_replay|include_story|monitor_live)$`)

type ConfigGetResult struct {
	ConfigPath          string          `json:"config_path"`
	Values              map[string]any  `json:"values"`
	SensitiveConfigured map[string]bool `json:"sensitive_configured"`
	AllowlistGroups     []string        `json:"allowlist_groups"`
	Backups             []string        `json:"backups"`
	RequiresRestartNote string          `json:"requires_restart_note"`
}

type FieldDiff struct {
	Before any `json:"before"`
	After  any `json:"after"`
}

type ConfigPatchResult struct {
	ConfigPath      string               `json:"config_path"`
	BackupFile      string               `json:"backup_file"`
	Changes         map[string]FieldDiff `json:"changes"`
	RequiresRestart bool                 `json:"requires_restart"`
	EffectNote      string               `json:"effect_note"`
}

type ConfigRollbackResult struct {
	ConfigPath      string `json:"config_path"`
	RestoredBackup  string `json:"restored_backup"`
	PreRollbackBak  string `json:"pre_rollback_backup,omitempty"`
	RequiresRestart bool   `json:"requires_restart"`
	EffectNote      string `json:"effect_note"`
}

func (s *Service) GetConfig(group string) (ConfigGetResult, error) {
	if strings.TrimSpace(s.cfg.ConfigPath) == "" {
		return ConfigGetResult{}, fmt.Errorf("%w: config_path not configured", ErrUnavailable)
	}
	raw, err := os.ReadFile(s.cfg.ConfigPath)
	if err != nil {
		return ConfigGetResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return ConfigGetResult{}, fmt.Errorf("%w: invalid yaml: %v", ErrUnavailable, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	values := make(map[string]any, len(doc))
	sensitiveConfigured := make(map[string]bool)
	group = strings.TrimSpace(strings.ToLower(group))

	for k, v := range doc {
		if IsSensitiveKey(k) {
			configured := isNonEmptyValue(v)
			sensitiveConfigured[k] = configured
			if group == "" {
				values[k] = RedactedValue
			}
			continue
		}
		if group != "" {
			if spec, ok := ConfigAllowlist[k]; ok {
				if spec.Group != group {
					continue
				}
			} else if !(group == "collector" && k == "collector_sources") {
				continue
			}
		}
		values[k] = redactNested(k, v)
	}
	backups, _ := s.listBackups()
	return ConfigGetResult{
		ConfigPath:          filepath.Base(s.cfg.ConfigPath),
		Values:              values,
		SensitiveConfigured: sensitiveConfigured,
		AllowlistGroups:     []string{"queue_retry", "cleanup_retention", "notifications", "collector", "upload_recording"},
		Backups:             backups,
		RequiresRestartNote: "Most config.yaml changes require vps_service(action='restart', service='gotobot') to take effect.",
	}, nil
}

func (s *Service) PatchConfig(updates map[string]any) (ConfigPatchResult, error) {
	if strings.TrimSpace(s.cfg.ConfigPath) == "" {
		return ConfigPatchResult{}, fmt.Errorf("%w: config_path not configured", ErrUnavailable)
	}
	if len(updates) == 0 {
		return ConfigPatchResult{}, fmt.Errorf("%w: updates map must not be empty", ErrInvalidArgument)
	}
	type parsedUpdate struct {
		key         string
		isSource    bool
		sourceIndex int
		sourceField string
		spec        ParamSpec
		normalized  any
	}
	var parsed []parsedUpdate
	keys := make([]string, 0, len(updates))
	for k := range updates {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		if IsSensitiveKey(key) {
			return ConfigPatchResult{}, fmt.Errorf("%w: %s is a protected credential/auth field", ErrForbiddenField, key)
		}
		val := updates[key]
		if m := reCollectorSourceField.FindStringSubmatch(key); m != nil {
			idx, _ := strconv.Atoi(m[1])
			b, err := coerceBool(val)
			if err != nil {
				return ConfigPatchResult{}, fmt.Errorf("%w: %s: %v", ErrInvalidArgument, key, err)
			}
			parsed = append(parsed, parsedUpdate{
				key:         key,
				isSource:    true,
				sourceIndex: idx,
				sourceField: m[2],
				normalized:  b,
			})
			continue
		}
		spec, ok := ConfigAllowlist[key]
		if !ok {
			return ConfigPatchResult{}, fmt.Errorf("%w: field %q is not in the writable allowlist", ErrInvalidArgument, key)
		}
		norm, err := validateParamValue(spec, val)
		if err != nil {
			return ConfigPatchResult{}, fmt.Errorf("%w: %s: %v", ErrInvalidArgument, key, err)
		}
		parsed = append(parsed, parsedUpdate{key: key, spec: spec, normalized: norm})
	}

	raw, err := os.ReadFile(s.cfg.ConfigPath)
	if err != nil {
		return ConfigPatchResult{}, fmt.Errorf("%w: read config: %v", ErrUnavailable, err)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return ConfigPatchResult{}, fmt.Errorf("%w: parse existing yaml: %v", ErrUnavailable, err)
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		root = yaml.Node{
			Kind:    yaml.DocumentNode,
			Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}},
		}
	}
	mapping := root.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return ConfigPatchResult{}, fmt.Errorf("%w: config root must be a YAML mapping", ErrInvalidArgument)
	}

	changes := make(map[string]FieldDiff, len(parsed))
	for _, u := range parsed {
		if u.isSource {
			before, err := setCollectorSourceField(mapping, u.sourceIndex, u.sourceField, u.normalized.(bool))
			if err != nil {
				return ConfigPatchResult{}, fmt.Errorf("%w: %s: %v", ErrInvalidArgument, u.key, err)
			}
			changes[u.key] = FieldDiff{Before: before, After: u.normalized}
		} else {
			before, err := setTopLevelNode(mapping, u.key, u.normalized)
			if err != nil {
				return ConfigPatchResult{}, fmt.Errorf("%w: %s: %v", ErrInvalidArgument, u.key, err)
			}
			changes[u.key] = FieldDiff{Before: before, After: u.normalized}
		}
	}

	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return ConfigPatchResult{}, fmt.Errorf("%w: encode yaml: %v", ErrInvalidArgument, err)
	}
	_ = enc.Close()
	candidate := out.Bytes()

	if s.cfg.ValidateConfig != nil {
		if err := s.cfg.ValidateConfig(candidate); err != nil {
			return ConfigPatchResult{}, fmt.Errorf("%w: config validation failed: %v", ErrInvalidArgument, err)
		}
	}

	bakName, err := s.writeBackup(raw)
	if err != nil {
		return ConfigPatchResult{}, fmt.Errorf("%w: write backup: %v", ErrUnavailable, err)
	}
	if err := atomicWriteFile(s.cfg.ConfigPath, candidate, 0600); err != nil {
		return ConfigPatchResult{}, fmt.Errorf("%w: atomic write: %v", ErrUnavailable, err)
	}
	return ConfigPatchResult{
		ConfigPath:      filepath.Base(s.cfg.ConfigPath),
		BackupFile:      bakName,
		Changes:         changes,
		RequiresRestart: true,
		EffectNote:      "Config persisted and validated. Run vps_service(action='restart', service='gotobot') to apply startup-loaded parameters.",
	}, nil
}

func (s *Service) RollbackConfig(backupName string) (ConfigRollbackResult, error) {
	if strings.TrimSpace(s.cfg.ConfigPath) == "" {
		return ConfigRollbackResult{}, fmt.Errorf("%w: config_path not configured", ErrUnavailable)
	}
	dir := filepath.Dir(s.cfg.ConfigPath)
	prefix := filepath.Base(s.cfg.ConfigPath) + ".bak."
	target := strings.TrimSpace(backupName)
	if target == "" {
		backups, err := s.listBackups()
		if err != nil || len(backups) == 0 {
			return ConfigRollbackResult{}, fmt.Errorf("%w: no backup files available", ErrNotFound)
		}
		target = backups[0]
	} else {
		if filepath.Base(target) != target || !strings.HasPrefix(target, prefix) || strings.Contains(target, "..") {
			return ConfigRollbackResult{}, fmt.Errorf("%w: invalid backup filename", ErrInvalidArgument)
		}
	}
	bakPath := filepath.Join(dir, target)
	bakBytes, err := os.ReadFile(bakPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ConfigRollbackResult{}, fmt.Errorf("%w: backup not found", ErrNotFound)
		}
		return ConfigRollbackResult{}, fmt.Errorf("%w: read backup: %v", ErrUnavailable, err)
	}
	var check any
	if err := yaml.Unmarshal(bakBytes, &check); err != nil {
		return ConfigRollbackResult{}, fmt.Errorf("%w: backup yaml invalid: %v", ErrInvalidArgument, err)
	}
	if s.cfg.ValidateConfig != nil {
		if err := s.cfg.ValidateConfig(bakBytes); err != nil {
			return ConfigRollbackResult{}, fmt.Errorf("%w: backup validation failed: %v", ErrInvalidArgument, err)
		}
	}
	var preBak string
	if cur, err := os.ReadFile(s.cfg.ConfigPath); err == nil {
		preBak, _ = s.writeBackup(cur)
	}
	if err := atomicWriteFile(s.cfg.ConfigPath, bakBytes, 0600); err != nil {
		return ConfigRollbackResult{}, fmt.Errorf("%w: restore config: %v", ErrUnavailable, err)
	}
	return ConfigRollbackResult{
		ConfigPath:      filepath.Base(s.cfg.ConfigPath),
		RestoredBackup:  target,
		PreRollbackBak:  preBak,
		RequiresRestart: true,
		EffectNote:      "Config restored from backup. Run vps_service(action='restart', service='gotobot') to apply.",
	}, nil
}

func (s *Service) listBackups() ([]string, error) {
	dir := filepath.Dir(s.cfg.ConfigPath)
	prefix := filepath.Base(s.cfg.ConfigPath) + ".bak."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	return names, nil
}

func (s *Service) writeBackup(raw []byte) (string, error) {
	stamp := time.Now().UTC().Format("20060102-150405.000")
	bakName := filepath.Base(s.cfg.ConfigPath) + ".bak." + stamp
	bakPath := filepath.Join(filepath.Dir(s.cfg.ConfigPath), bakName)
	if err := atomicWriteFile(bakPath, raw, 0600); err != nil {
		return "", err
	}
	return bakName, nil
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".vps-config-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func validateParamValue(spec ParamSpec, val any) (any, error) {
	switch spec.Kind {
	case KindInt, KindInt64:
		n, err := coerceInt64(val)
		if err != nil {
			return nil, err
		}
		if spec.Min != nil && n < *spec.Min {
			return nil, fmt.Errorf("must be >= %d", *spec.Min)
		}
		if spec.Max != nil && n > *spec.Max {
			return nil, fmt.Errorf("must be <= %d", *spec.Max)
		}
		if spec.Kind == KindInt {
			return int(n), nil
		}
		return n, nil
	case KindBool:
		return coerceBool(val)
	case KindDuration:
		str, ok := val.(string)
		if !ok || strings.TrimSpace(str) == "" {
			return nil, errors.New("must be a non-empty Go duration string (e.g. 5s, 2h, 30m)")
		}
		d, err := time.ParseDuration(strings.TrimSpace(str))
		if err != nil {
			return nil, fmt.Errorf("invalid duration %q: %v", str, err)
		}
		if spec.Min != nil && int64(d) < *spec.Min {
			return nil, fmt.Errorf("duration must be >= %s", time.Duration(*spec.Min))
		}
		return strings.TrimSpace(str), nil
	case KindString:
		str, ok := val.(string)
		if !ok {
			return nil, errors.New("must be a string")
		}
		str = strings.TrimSpace(str)
		if len(spec.AllowedValues) > 0 {
			matched := false
			for _, allowed := range spec.AllowedValues {
				if str == allowed {
					matched = true
					break
				}
			}
			if !matched {
				return nil, fmt.Errorf("must be one of %v", spec.AllowedValues)
			}
		}
		return str, nil
	case KindStringMap:
		rawMap, ok := val.(map[string]any)
		if !ok {
			if sm, ok2 := val.(map[string]string); ok2 {
				return sm, nil
			}
			return nil, errors.New("must be a string-to-string object")
		}
		out := make(map[string]string, len(rawMap))
		for k, v := range rawMap {
			sv, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("map value for %q must be a string", k)
			}
			out[k] = sv
		}
		return out, nil
	default:
		return nil, errors.New("unsupported parameter type")
	}
}

func coerceInt64(v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		if n != float64(int64(n)) {
			return 0, errors.New("must be an integer")
		}
		return int64(n), nil
	default:
		return 0, errors.New("must be an integer")
	}
}

func coerceBool(v any) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, errors.New("must be a boolean")
	}
	return b, nil
}

func setTopLevelNode(mapping *yaml.Node, key string, val any) (any, error) {
	var encoded yaml.Node
	if err := encoded.Encode(val); err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			var before any
			_ = mapping.Content[i+1].Decode(&before)
			encoded.HeadComment = mapping.Content[i+1].HeadComment
			encoded.LineComment = mapping.Content[i+1].LineComment
			mapping.Content[i+1] = &encoded
			return before, nil
		}
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&encoded,
	)
	return nil, nil
}

func setCollectorSourceField(mapping *yaml.Node, idx int, field string, val bool) (any, error) {
	var seq *yaml.Node
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "collector_sources" {
			seq = mapping.Content[i+1]
			break
		}
	}
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil, errors.New("collector_sources is not configured as a list")
	}
	if idx < 0 || idx >= len(seq.Content) {
		return nil, fmt.Errorf("index %d out of range (len=%d)", idx, len(seq.Content))
	}
	item := seq.Content[idx]
	if item.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("collector_sources[%d] is not a mapping", idx)
	}
	return setTopLevelNode(item, field, val)
}

func isNonEmptyValue(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func redactNested(parentKey string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if IsSensitiveKey(k) {
				out[k] = RedactedValue
			} else {
				out[k] = redactNested(k, val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactNested(parentKey, item)
		}
		return out
	default:
		return v
	}
}

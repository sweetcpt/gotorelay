package mcpaction

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"unicode"
)

// Grants must name precise objects. No wildcard, regular expression, implicit
// owner authority or client-supplied scopes. Related includes every allowed
// binding/route target affected by the operation. New objects use a fixed
// new:<kind> object plus the exact requested name/identity in the signed plan.
type Grant struct {
	Action  string   `json:"action" yaml:"action"`
	Objects []string `json:"objects" yaml:"objects"`
	Related []string `json:"related,omitempty" yaml:"related,omitempty"`
	Direct  bool     `json:"direct,omitempty" yaml:"direct,omitempty"`
}
type Definition struct {
	Action        string   `json:"action"`
	Scope         string   `json:"scope"`
	Risk          string   `json:"risk"`
	Fields        []string `json:"fields"`
	DirectAllowed bool     `json:"direct_allowed"`
}

var definitions = map[string]Definition{
	"submit_media":             {"submit_media", ScopeTask, RiskDelivery, []string{"url", "related", "targets"}, false},
	"redeliver_target":         {"redeliver_target", ScopeRedeliver, RiskDelivery, []string{"related"}, false},
	"resolve_task":             {"resolve_task", ScopeResolve, RiskManagement, []string{"related", "name"}, false},
	"retry_task":               {"retry_task", ScopeTask, RiskDelivery, []string{"related"}, false},
	"cancel_task":              {"cancel_task", ScopeTask, RiskManagement, nil, false},
	"run_collector":            {"run_collector", ScopeMonitor, RiskDelivery, []string{"related"}, false},
	"create_person":            {"create_person", ScopeMonitor, RiskManagement, []string{"name"}, false},
	"rename_person":            {"rename_person", ScopeMonitor, RiskManagement, []string{"name"}, true},
	"bind_source":              {"bind_source", ScopeMonitor, RiskManagement, []string{"related"}, false},
	"create_source":            {"create_source", ScopeMonitor, RiskManagement, []string{"platform", "public_id", "name", "url", "enabled"}, false},
	"set_source_enabled":       {"set_source_enabled", ScopeMonitor, RiskManagement, []string{"enabled"}, false},
	"set_monitor_config":       {"set_monitor_config", ScopeMonitor, RiskManagement, []string{"number", "number2", "enabled"}, false},
	"add_recorder_room":        {"add_recorder_room", ScopeRecording, RiskManagement, []string{"public_id"}, false},
	"update_streamlink_target": {"update_streamlink_target", ScopeRecording, RiskManagement, []string{"name", "number", "number2", "enabled"}, false},
	"set_streamlink_settings":  {"set_streamlink_settings", ScopeRecording, RiskManagement, []string{"number", "number2", "enabled"}, false},
	"probe_showroom":           {"probe_showroom", ScopeProbe, RiskProbe, nil, true},
	"probe_streamlink":         {"probe_streamlink", ScopeProbe, RiskProbe, nil, true},
	"verify_account":           {"verify_account", ScopeProbe, RiskProbe, nil, true},
	"set_upload_priority":      {"set_upload_priority", ScopeConfig, RiskManagement, []string{"values"}, false},
	"create_route":             {"create_route", ScopeConfig, RiskManagement, []string{"name", "platform", "related", "targets", "enabled", "number", "required"}, false},
	"update_route":             {"update_route", ScopeConfig, RiskManagement, []string{"name", "platform", "related", "targets", "enabled", "number", "required"}, false},
	"set_delivery_rule":        {"set_delivery_rule", ScopeConfig, RiskManagement, []string{"enabled", "targets", "related", "platform", "values"}, false},
	"set_notification_rule":    {"set_notification_rule", ScopeConfig, RiskManagement, []string{"name", "values", "targets", "enabled"}, false},
	"set_target_enabled":       {"set_target_enabled", ScopeConfig, RiskManagement, []string{"enabled"}, false},
	"set_account_enabled":      {"set_account_enabled", ScopeConfig, RiskManagement, []string{"enabled"}, false},
	"set_integration_enabled":  {"set_integration_enabled", ScopeConfig, RiskManagement, []string{"enabled"}, false},
}

func DefinitionFor(action string) (Definition, bool) {
	d, ok := definitions[action]
	d.Fields = append([]string{}, d.Fields...)
	return d, ok
}

// RequiresConfirm reports whether an action requires an explicit confirm=true
// parameter even when owner direct mode is enabled.
func RequiresConfirm(action string) bool {
	return action == "redeliver_target" || action == "cancel_task"
}
func ValidScope(s string) bool {
	switch s {
	case ScopeRedeliver, ScopeResolve, ScopeTask, ScopeMonitor, ScopeRecording, ScopeConfig, ScopeProbe, ScopeOperations:
		return true
	}
	return false
}
func SafeID(s string) bool {
	if s == "" || len(s) > 160 || s == "." || strings.Contains(s, "..") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:", c)) {
			return false
		}
	}
	return true
}
func safeName(s string) bool {
	if s == "" || strings.TrimSpace(s) != s || len(s) > 240 || len([]rune(s)) > 80 {
		return false
	}
	for _, c := range s {
		if !(unicode.IsLetter(c) || unicode.IsMark(c) || unicode.IsDigit(c) || strings.ContainsRune(" _-.()・（）ー", c)) {
			return false
		}
	}
	lower := strings.ToLower(s)
	for _, bad := range []string{"password", "authorization", "cookie", "bearer", "secret", "token", "session", "credential", "apikey", "api_key"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	return true
}
func validSet(v []string, max int) bool {
	return validSetWithWildcard(v, max, false)
}
func validSetWithWildcard(v []string, max int, allowWildcard bool) bool {
	if len(v) > max {
		return false
	}
	seen := map[string]bool{}
	for _, s := range v {
		if allowWildcard && s == "*" {
			if seen[s] {
				return false
			}
			seen[s] = true
			continue
		}
		if !SafeID(s) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}
func contains(v []string, s string) bool {
	for _, x := range v {
		if x == s {
			return true
		}
	}
	return false
}
func matchesGrantValue(v []string, s string) bool {
	return contains(v, "*") || contains(v, s)
}

func ValidateRequest(r Request) error {
	d, ok := DefinitionFor(r.Action)
	if !ok || !SafeID(r.Object) {
		return ErrInvalid
	}
	supplied := map[string]bool{"related": r.Related != "", "name": r.Name != "", "platform": r.Platform != "", "public_id": r.PublicID != "", "url": r.URL != "", "enabled": r.Enabled != nil, "number": r.Number != nil, "number2": r.Number2 != nil, "values": r.Values != nil, "targets": r.Targets != nil, "required": r.Required != nil}
	for f, present := range supplied {
		if present && !contains(d.Fields, f) {
			return ErrInvalid
		}
	}
	if r.Related != "" && !SafeID(r.Related) || r.Platform != "" && !SafeID(r.Platform) || r.PublicID != "" && !SafeID(r.PublicID) || r.Name != "" && !safeName(r.Name) || !validSet(r.Values, 16) || !validSet(r.Targets, 16) {
		return ErrInvalid
	}
	if r.Number != nil && (*r.Number < 0 || *r.Number > 86400) || r.Number2 != nil && (*r.Number2 < 0 || *r.Number2 > 86400) {
		return ErrInvalid
	}
	if r.URL != "" {
		// The actual media/backend validator must also enforce hostname, canonical
		// platform path, port, DNS and network egress. This is only a size/syntax gate.
		u, e := url.Parse(r.URL)
		if e != nil || len(r.URL) > 1024 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || strings.ContainsAny(r.URL, "\r\n\t\\") {
			return ErrInvalid
		}
	}
	return nil
}

func ValidatePolicy(scopes []string, grants []Grant) error {
	return ValidatePolicyWithMode(scopes, grants, false)
}

func ValidatePolicyWithMode(scopes []string, grants []Grant, ownerDirectMode bool) error {
	if (!ownerDirectMode && len(grants) == 0) || len(grants) > len(definitions) {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, s := range scopes {
		if !ValidScope(s) || seen[s] {
			return ErrInvalid
		}
		seen[s] = true
	}
	if !seen[ScopeOperations] {
		return ErrInvalid
	}
	actions := map[string]bool{}
	for _, g := range grants {
		d, ok := DefinitionFor(g.Action)
		if !ok || actions[g.Action] || !seen[d.Scope] || len(g.Objects) == 0 || !validSetWithWildcard(g.Objects, 100, ownerDirectMode) || !validSetWithWildcard(g.Related, 100, ownerDirectMode) || (!ownerDirectMode && g.Direct && !d.DirectAllowed) {
			return ErrInvalid
		}
		actions[g.Action] = true
	}
	return nil
}
func copyGrants(gs []Grant) []Grant {
	out := append([]Grant{}, gs...)
	for i := range out {
		out[i].Objects = append([]string{}, out[i].Objects...)
		out[i].Related = append([]string{}, out[i].Related...)
		sort.Strings(out[i].Objects)
		sort.Strings(out[i].Related)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Action < out[j].Action })
	return out
}
func macHex(key []byte, domain string, v any) string {
	b, _ := json.Marshal(v)
	h := hmac.New(sha256.New, key)
	h.Write([]byte(domain))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func safeDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func sameMAC(a, b string) bool { return len(a) == len(b) && hmac.Equal([]byte(a), []byte(b)) }

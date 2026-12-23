package taskread

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Security contract (third round):
//   - cursors are HMAC-signed and bound to service identity, node, the full
//     canonical filter (including limit and the fixed query time boundary),
//     and an expiry. A plain Base64 blob is NOT a signature.
//   - sensitive low-entropy IDs get keyed (HMAC) aliases, not bare SHA-256,
//     so an offline dictionary cannot invert them.
//   - free text is never echoed: only fixed safety codes are emitted.
const (
	cursorVersion     = 1
	minSecretLen      = 16
	defaultCursorTTL  = 10 * time.Minute
	maxCursorTokenLen = 2048
)

var (
	ErrInvalidCursor  = errors.New("invalid pagination cursor")
	ErrExpiredCursor  = errors.New("expired pagination cursor")
	ErrInvalidID      = errors.New("invalid task id")
	ErrCursorNotReady = errors.New("cursor signing is not configured")
)

// SecurityConfig configures cursor signing and alias keying. The MCP-004
// entry point must inject a stable secret and the authenticated service/node
// identity. This package never authenticates callers itself.
type SecurityConfig struct {
	Secret          []byte        // HMAC key for cursors and aliases; >= 16 bytes
	ServiceID       string        // authenticated internal service identity
	NodeID          string        // server-side node id, never caller-supplied
	TTL             time.Duration // cursor lifetime; default 10m, capped at 30m
	OwnerDirectMode bool          // relax non-credential readability while still redacting secrets
}

// cursorPayload is signed verbatim. It binds identity, query and freshness.
type cursorPayload struct {
	V    int     `json:"v"`
	Svc  string  `json:"svc"`
	Node string  `json:"node"`
	F    string  `json:"f"`    // canonical filter+limit+asOf hash
	Exp  int64   `json:"exp"`  // unix seconds
	AsOf int64   `json:"asof"` // fixed query reference time, unix nanos
	WM   sortKey `json:"wm"`   // snapshot watermark (largest sort key)
	Last sortKey `json:"last"` // last returned sort key (keyset anchor)
}

// subCursorPayload paginates the detail sub-resources (receipts/media).
type subCursorPayload struct {
	V      int    `json:"v"`
	Svc    string `json:"svc"`
	Node   string `json:"node"`
	Kind   string `json:"kind"` // "receipts" | "media"
	TaskID string `json:"task"`
	F      string `json:"f"`
	Exp    int64  `json:"exp"`
	Last   int    `json:"last"` // last returned index + 1
}

// sortKey is a total order matching the list ordering: failed-first group,
// created_at descending, task id ascending.
type sortKey struct {
	G  int    `json:"g"`
	T  int64  `json:"t"`
	ID string `json:"id"`
}

func lessSortKey(a, b sortKey) bool {
	if a.G != b.G {
		return a.G < b.G
	}
	if a.T != b.T {
		return a.T > b.T
	}
	return a.ID < b.ID
}

func newSecret() []byte {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// Fail closed. Production always configures an injected key.
		return nil
	}
	return buf
}

func hmacHex(secret []byte, data string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil))
}

// sha256sum is used only for the non-secret canonical filter binding string;
// it is NOT used for anonymity (see keyedAlias for that).
func sha256sum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func signToken(secret []byte, payload any) (string, error) {
	if len(secret) < minSecretLen {
		return "", ErrCursorNotReady
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	sig := base64.RawURLEncoding.EncodeToString([]byte(hmacHex(secret, body)))
	return body + "." + sig, nil
}

func splitToken(secret []byte, token string, target any) error {
	if len(secret) < minSecretLen {
		return ErrCursorNotReady
	}
	if token == "" {
		return ErrInvalidCursor
	}
	if len(token) > maxCursorTokenLen {
		return ErrInvalidCursor
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ErrInvalidCursor
	}
	sigRaw, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return ErrInvalidCursor
	}
	want := []byte(hmacHex(secret, parts[0]))
	if !hmac.Equal(sigRaw, want) {
		return ErrInvalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil || len(raw) == 0 {
		return ErrInvalidCursor
	}
	return json.Unmarshal(raw, target)
}

// keyedAlias is an HMAC-based, stable, non-invertible alias for a low-entropy
// identifier. Unlike bare SHA-256 it resists offline guessing.
func KeyedAlias(secret []byte, prefix, raw string) string { return keyedAlias(secret, prefix, raw) }

func keyedAlias(secret []byte, prefix, raw string) string {
	raw = strings.TrimSpace(raw)
	if len(secret) < minSecretLen || raw == "" {
		return ""
	}
	return prefix + hmacHex(secret, raw)[:16]
}

// SafetyCode is a fixed, closed set of human-safe classifications. Raw error
// and warning strings are NEVER returned to MCP callers.
type SafetyCode string

const (
	SafetyNone            SafetyCode = "none"
	SafetyAttention       SafetyCode = "attention_needed"
	SafetyDownloadFailed  SafetyCode = "download_failed"
	SafetyDeliveryFailed  SafetyCode = "delivery_failed"
	SafetyDeliveryPartial SafetyCode = "delivery_partial"
	SafetyDeliveryUnknown SafetyCode = "delivery_uncertain"
	SafetyCleanupBlocked  SafetyCode = "cleanup_blocked"
	SafetyQuarantined     SafetyCode = "quarantined"
	SafetyCanceled        SafetyCode = "canceled"
	SafetyUnknown         SafetyCode = "unknown"
)

// safetyDescription maps a code to a fixed, non-upstream description.
func safetyDescription(code SafetyCode) string {
	switch code {
	case SafetyNone:
		return "no known issue"
	case SafetyAttention:
		return "operator attention recorded; details withheld from MCP"
	case SafetyDownloadFailed:
		return "source download failed before delivery"
	case SafetyDeliveryFailed:
		return "one or more targets failed; no uncertain outcome"
	case SafetyDeliveryPartial:
		return "some targets succeeded while others failed"
	case SafetyDeliveryUnknown:
		return "at least one target outcome is uncertain; manual reconciliation required"
	case SafetyCleanupBlocked:
		return "media retained because a cleanup gate is open"
	case SafetyQuarantined:
		return "artifact is quarantined and preserved"
	case SafetyCanceled:
		return "operator canceled the task"
	case SafetyUnknown:
		return "state not recognized; treat as unknown"
	default:
		return "state not recognized; treat as unknown"
	}
}

// safeDisplay returns a human-useful but safe display name. It rejects IDs
// that look like chat/group numbers, URLs, paths, credentials or control
// characters; otherwise the caller falls back to a keyed alias.
func safeDisplay(raw string, maxLen int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxLen {
		return ""
	}
	if strings.ContainsAny(raw, ":/\\@?&#%=+") && !strings.HasPrefix(raw, "@") {
		return ""
	}
	digits := 0
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
		if unicode.IsDigit(r) {
			digits++
			continue
		}
		if unicode.IsLetter(r) || r == ' ' || r == '_' || r == '-' || r == '.' || r == '@' {
			continue
		}
		return ""
	}
	// A long numeric string is likely a real chat/group/account ID.
	if digits >= 5 && digits*2 > len([]rune(raw)) {
		return ""
	}
	return raw
}

var (
	ownerAuthSchemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	ownerSecretKVRe   = regexp.MustCompile(`(?i)\b(token|cookie|sessionid|session_id|password|passwd|secret|api[_-]?key|authorization|x-mcp-[a-z-]*token|x-auth-token|cf-access-client-secret|access_token|refresh_token|auth_token|ct0|sessdata|bili_jct)\s*([=:])\s*([^\s;,"'&]+)`)
	ownerURLCredsRe   = regexp.MustCompile(`(?i)(https?://)([^/\s:@]+):([^/\s@]+)@`)
)

// sanitizeOwnerText keeps diagnostic and non-credential business strings
// readable for owner direct mode while strictly redacting credentials, tokens,
// cookies, passwords, and embedded URL secrets.
func sanitizeOwnerText(raw string, maxLen int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = ownerURLCredsRe.ReplaceAllString(s, `${1}<REDACTED>@`)
	s = ownerAuthSchemeRe.ReplaceAllString(s, `${1} <REDACTED>`)
	s = ownerSecretKVRe.ReplaceAllString(s, `${1}${2}<REDACTED>`)
	s = strings.TrimSpace(s)
	if maxLen > 0 {
		runes := []rune(s)
		if len(runes) > maxLen {
			s = string(runes[:maxLen])
		}
	}
	return s
}

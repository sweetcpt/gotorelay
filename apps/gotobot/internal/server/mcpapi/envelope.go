package mcpapi

import (
	"encoding/json"
	"net/http"
	"time"
)

// Error codes are a fixed, bounded vocabulary. Messages are fixed safe strings;
// internal errors are logged server-side but never echoed to the client.
const (
	ErrInvalidArgument     = "INVALID_ARGUMENT"
	ErrUnauthenticated     = "UNAUTHENTICATED"
	ErrForbidden           = "FORBIDDEN"
	ErrForbiddenField      = "FORBIDDEN_FIELD"
	ErrNotFound            = "NOT_FOUND"
	ErrMethodNotAllowed    = "METHOD_NOT_ALLOWED"
	ErrRateLimited         = "RATE_LIMITED"
	ErrDisabled            = "DISABLED"
	ErrProviderUnavailable = "PROVIDER_UNAVAILABLE"
	ErrUpstreamUnavailable = "UPSTREAM_UNAVAILABLE"
	ErrResponseTooLarge    = "RESPONSE_TOO_LARGE"
	ErrInternal            = "INTERNAL"
	ErrTimeout             = "TIMEOUT"
	ErrConflict            = "CONFLICT"
	ErrSourceMissing       = "SOURCE_MISSING"
	ErrActionBlocked       = "ACTION_BLOCKED"
	ErrActionUnsupported   = "ACTION_UNSUPPORTED"
	ErrActionUncertain     = "ACTION_UNCERTAIN"
)

type successEnvelope struct {
	APIVersion string      `json:"api_version"`
	Data       interface{} `json:"data"`
	ObservedAt string      `json:"observed_at"`
	Freshness  Freshness   `json:"freshness"`
}

type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

type errorEnvelope struct {
	APIVersion string    `json:"api_version"`
	Error      errorBody `json:"error"`
}

// safeMessage maps a code to a fixed, non-sensitive description. It never
// includes upstream text, paths, IDs or stack traces.
func safeMessage(code string) string {
	switch code {
	case ErrInvalidArgument:
		return "invalid argument"
	case ErrUnauthenticated:
		return "authentication required"
	case ErrForbidden:
		return "permission denied"
	case ErrForbiddenField:
		return "credential or protected field cannot be modified"
	case ErrNotFound:
		return "object not found"
	case ErrMethodNotAllowed:
		return "method not allowed"
	case ErrConflict:
		return "operation plan, approval or idempotency conflict"
	case ErrSourceMissing:
		return "retained source missing or unsafe; no retry queued"
	case ErrActionBlocked:
		return "operation blocked by policy or another active operation"
	case ErrActionUnsupported:
		return "operation is not supported by the configured owner"
	case ErrActionUncertain:
		return "operation outcome is uncertain; query the existing operation instead of repeating it"
	case ErrRateLimited:
		return "rate limited; retry later"
	case ErrDisabled:
		return "MCP API disabled"
	case ErrProviderUnavailable:
		return "query provider not configured"
	case ErrUpstreamUnavailable:
		return "upstream unavailable"
	case ErrTimeout:
		return "query deadline exceeded"
	case ErrResponseTooLarge:
		return "response exceeds limit"
	default:
		return "request could not be completed"
	}
}

func writeSuccess(w http.ResponseWriter, data interface{}, freshness Freshness) {
	writeJSON(w, http.StatusOK, successEnvelope{
		APIVersion: APIVersion,
		Data:       data,
		ObservedAt: time.Now().UTC().Format(time.RFC3339),
		Freshness:  freshness,
	})
}

// writeError writes the unified error envelope. retriable is a fixed property
// of the code, not a client-supplied flag.
func writeError(w http.ResponseWriter, status int, code string) {
	retriable := code == ErrRateLimited || code == ErrProviderUnavailable || code == ErrUpstreamUnavailable || code == ErrTimeout
	writeJSON(w, status, errorEnvelope{
		APIVersion: APIVersion,
		Error: errorBody{
			Code:      code,
			Message:   safeMessage(code),
			Retriable: retriable,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

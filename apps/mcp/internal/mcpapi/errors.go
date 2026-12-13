package mcpapi

// SafeError is the sanitized error surfaced to the model. Message is a fixed,
// non-sensitive sentence; upstream bodies, auth headers, stack traces and
// private paths are never copied into it. Retriable follows the frozen API's
// error contract.
type SafeError struct {
	Code      string `json:"code" jsonschema:"stable machine-readable error code"`
	Message   string `json:"message" jsonschema:"fixed non-sensitive description"`
	Retriable bool   `json:"retriable" jsonschema:"whether a later retry may succeed"`
}

func (e *SafeError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

func safe(code, message string, retriable bool) *SafeError {
	return &SafeError{Code: code, Message: message, Retriable: retriable}
}

// Client-visible codes. Codes mirror the frozen machine API and MCP-002 §5.1.
var (
	ErrInvalidArgument   = safe("INVALID_ARGUMENT", "invalid argument", false)
	ErrNotFound          = safe("NOT_FOUND", "requested object was not found or is not authorized", false)
	ErrUnauthenticated   = safe("UNAUTHENTICATED", "upstream rejected the machine credential", false)
	ErrForbidden         = safe("FORBIDDEN", "caller lacks the required scope", false)
	ErrRateLimited       = safe("RATE_LIMITED", "upstream rate limit reached; retry later", true)
	ErrDisabled          = safe("UPSTREAM_DISABLED", "machine API is disabled for this instance", true)
	ErrTimeout           = safe("UPSTREAM_TIMEOUT", "upstream did not respond in time", true)
	ErrUnavailable       = safe("UPSTREAM_UNAVAILABLE", "upstream is unavailable", true)
	ErrMalformed         = safe("UPSTREAM_MALFORMED", "upstream returned an unreadable response", false)
	ErrContract          = safe("CONTRACT_MISMATCH", "upstream response did not match the frozen machine contract", false)
	ErrTooLarge          = safe("RESPONSE_TOO_LARGE", "upstream response exceeded the size limit", false)
	ErrConflict          = safe("CONFLICT", "operation plan or idempotency conflict", false)
	ErrActionBlocked     = safe("ACTION_BLOCKED", "operation blocked by policy or active operation", false)
	ErrActionUnsupported = safe("ACTION_UNSUPPORTED", "operation unsupported by configured owner", false)
	ErrActionUncertain   = safe("ACTION_UNCERTAIN", "outcome uncertain; query the same operation", false)
	ErrRedirect          = safe("REDIRECT_REJECTED", "upstream redirect is not allowed", false)
)

// FromHTTPStatus maps a non-200 status to a fixed safe error. It never reads
// the upstream body text. 429 and 503 get distinct, documented semantics.
func FromHTTPStatus(status int) *SafeError {
	switch status {
	case 401:
		return ErrUnauthenticated
	case 403:
		return ErrForbidden
	case 404:
		return ErrNotFound
	case 405:
		return safe("METHOD_NOT_ALLOWED", "upstream rejected the method", false)
	case 409:
		return ErrConflict
	case 422:
		return ErrActionUnsupported
	case 408, 504:
		return ErrTimeout
	case 429:
		return ErrRateLimited
	case 503:
		return ErrDisabled
	default:
		if status >= 500 {
			return ErrUnavailable
		}
		if status >= 400 {
			return ErrInvalidArgument
		}
		return ErrUnavailable
	}
}

// FromWireCode maps an upstream error envelope code to a fixed safe error.
// The upstream message is deliberately discarded: only the code is trusted,
// and even that is mapped through a fixed table rather than echoed.
func FromWireCode(code string, retriable bool) *SafeError {
	switch code {
	case "CONFLICT":
		return ErrConflict
	case "SOURCE_MISSING":
		return safe("SOURCE_MISSING", "retained source missing or unsafe; no retry queued", false)
	case "ACTION_BLOCKED":
		return ErrActionBlocked
	case "ACTION_UNSUPPORTED":
		return ErrActionUnsupported
	case "ACTION_UNCERTAIN":
		return ErrActionUncertain
	case "UNAUTHENTICATED":
		return ErrUnauthenticated
	case "FORBIDDEN", "SCOPE_DENIED":
		return ErrForbidden
	case "NOT_FOUND":
		return ErrNotFound
	case "RATE_LIMITED":
		return ErrRateLimited
	case "DISABLED", "UPSTREAM_DISABLED":
		return ErrDisabled
	case "RESPONSE_TOO_LARGE":
		return ErrTooLarge
	case "INVALID_ARGUMENT":
		return ErrInvalidArgument
	case "UPSTREAM_TIMEOUT", "TIMEOUT":
		return ErrTimeout
	case "UPSTREAM_UNAVAILABLE", "DEPENDENCY_UNAVAILABLE", "PROVIDER_UNAVAILABLE":
		return ErrUnavailable
	default:
		// Unknown wire code: do not echo it. Return nil so the caller falls back
		// to the authoritative HTTP status mapping (e.g. 429 must stay
		// RATE_LIMITED regardless of an unrecognized upstream code).
		return nil
	}
}

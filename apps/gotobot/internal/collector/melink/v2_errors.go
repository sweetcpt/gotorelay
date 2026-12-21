package melink

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// V2Stage identifies where a LINK 2.x failure occurred so operators can
// distinguish gateway precheck, auth/refresh, rooms, messages, and media errors.
type V2Stage string

const (
	StageGatewayPrecheck V2Stage = "gateway_precheck"
	StageLoginRefresh    V2Stage = "login_refresh"
	StageRooms           V2Stage = "rooms"
	StageMessages        V2Stage = "messages"
	StageMedia           V2Stage = "media"
)

// Connect RPC error codes from the Connect protocol spec.
const (
	ConnectCodeCanceled           = "canceled"
	ConnectCodeUnknown            = "unknown"
	ConnectCodeInvalidArgument    = "invalid_argument"
	ConnectCodeDeadlineExceeded   = "deadline_exceeded"
	ConnectCodeNotFound           = "not_found"
	ConnectCodePermissionDenied   = "permission_denied"
	ConnectCodeResourceExhausted  = "resource_exhausted"
	ConnectCodeFailedPrecondition = "failed_precondition"
	ConnectCodeUnavailable        = "unavailable"
	ConnectCodeUnauthenticated    = "unauthenticated"
	ConnectCodeInternal           = "internal"
)

// Known LINK 2.x ErrorReason names used for auth and state decisions.
var terminalAuthReasons = map[string]bool{
	"CREDENTIAL_INVALID":       true,
	"ACCOUNT_LOCKED":           true,
	"ACCOUNT_LOCKED_PERMANENT": true,
	"ACCOUNT_SUSPENDED":        true,
	"ACCOUNT_DELETED":          true,
	"SESSION_INVALID":          true,
}

var reauthReasons = map[string]bool{
	"CONSENT_REQUIRED":           true,
	"TENANT_MEMBERSHIP_REQUIRED": true,
	"TENANT_NOT_JOINABLE":        true,
}

var retryableConnectCodes = map[string]bool{
	ConnectCodeUnavailable:       true,
	ConnectCodeDeadlineExceeded:  true,
	ConnectCodeResourceExhausted: true,
	ConnectCodeInternal:          true,
	ConnectCodeUnknown:           true,
}

// V2Error is a structured, stage-tagged LINK 2.x transport or RPC error.
// It never contains tokens, passwords, or signed media URLs.
type V2Error struct {
	Stage      V2Stage
	HTTPStatus int
	Code       string
	Reason     string
	Message    string
	RetryAfter time.Duration
	Temporary  bool
	Err        error
}

func (e *V2Error) Error() string {
	parts := make([]string, 0, 4)
	if e.Stage != "" {
		parts = append(parts, "stage="+string(e.Stage))
	}
	if e.HTTPStatus > 0 {
		parts = append(parts, fmt.Sprintf("http=%d", e.HTTPStatus))
	}
	if e.Code != "" {
		parts = append(parts, "code="+e.Code)
	}
	if e.Reason != "" {
		parts = append(parts, "reason="+e.Reason)
	}
	msg := strings.TrimSpace(e.Message)
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	if msg != "" {
		parts = append(parts, msg)
	}
	return "LINK v2 error (" + strings.Join(parts, ", ") + ")"
}

func (e *V2Error) Unwrap() error {
	return e.Err
}

// IsForbidden reports HTTP 403 or Connect permission_denied errors.
func (e *V2Error) IsForbidden() bool {
	return e.HTTPStatus == http.StatusForbidden || e.Code == ConnectCodePermissionDenied
}

// IsUnauthenticated reports HTTP 401 or Connect unauthenticated errors.
func (e *V2Error) IsUnauthenticated() bool {
	return e.HTTPStatus == http.StatusUnauthorized || e.Code == ConnectCodeUnauthenticated
}

// IsTerminalAuth reports errors that must transition the session to SAFE_STOPPED.
func (e *V2Error) IsTerminalAuth() bool {
	return terminalAuthReasons[strings.ToUpper(strings.TrimSpace(e.Reason))]
}

// RequiresReauth reports errors that require user action via the official client.
func (e *V2Error) RequiresReauth() bool {
	return reauthReasons[strings.ToUpper(strings.TrimSpace(e.Reason))]
}

// IsRetryableCode reports transient Connect codes safe to retry on idempotent calls.
func (e *V2Error) IsRetryableCode() bool {
	if e.Temporary {
		return true
	}
	return retryableConnectCodes[strings.ToLower(strings.TrimSpace(e.Code))]
}

// ParseConnectError decodes a Connect JSON error body, extracting code, message,
// and any embedded ErrorReason string.
func ParseConnectError(stage V2Stage, httpStatus int, retryAfter time.Duration, body []byte) *V2Error {
	verr := &V2Error{
		Stage:      stage,
		HTTPStatus: httpStatus,
		RetryAfter: retryAfter,
		Code:       connectCodeFromHTTP(httpStatus),
	}
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details []struct {
			Type  string          `json:"type"`
			Value string          `json:"value"`
			Debug json.RawMessage `json:"debug"`
		} `json:"details"`
	}
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil {
		if strings.TrimSpace(payload.Code) != "" {
			verr.Code = strings.TrimSpace(payload.Code)
		}
		verr.Message = strings.TrimSpace(payload.Message)
		for _, detail := range payload.Details {
			if reason := extractReasonFromDebug(detail.Debug); reason != "" {
				verr.Reason = reason
				break
			}
		}
	}
	if verr.Message == "" {
		verr.Message = fmt.Sprintf("HTTP %d", httpStatus)
	}
	return verr
}

func extractReasonFromDebug(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	for _, key := range []string{"reason", "errorReason", "error_reason"} {
		if val, ok := obj[key].(string); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func connectCodeFromHTTP(status int) string {
	switch status {
	case http.StatusBadRequest:
		return ConnectCodeInvalidArgument
	case http.StatusUnauthorized:
		return ConnectCodeUnauthenticated
	case http.StatusForbidden:
		return ConnectCodePermissionDenied
	case http.StatusNotFound:
		return ConnectCodeNotFound
	case http.StatusTooManyRequests:
		return ConnectCodeResourceExhausted
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return ConnectCodeDeadlineExceeded
	case http.StatusServiceUnavailable, http.StatusBadGateway:
		return ConnectCodeUnavailable
	case http.StatusInternalServerError:
		return ConnectCodeInternal
	default:
		if status >= 500 {
			return ConnectCodeUnavailable
		}
		return ConnectCodeUnknown
	}
}

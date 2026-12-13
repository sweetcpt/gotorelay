package mcpapi

import (
	"encoding/json"
	"fmt"
	"time"
)

// decodeEnvelope decodes and validates the frozen success envelope shell, then
// unmarshals Data into the caller-provided concrete DTO. Validation is strict:
// a wrong api_version, a missing/invalid observed_at, or an unknown freshness
// value is a CONTRACT_MISMATCH. No raw JSON is ever returned to the caller.
func decodeEnvelope(body []byte, data any) *SafeError {
	var shell struct {
		APIVersion string          `json:"api_version"`
		Data       json.RawMessage `json:"data"`
		ObservedAt string          `json:"observed_at"`
		Freshness  string          `json:"freshness"`
	}
	if err := json.Unmarshal(body, &shell); err != nil {
		return ErrMalformed
	}
	if shell.APIVersion != APIVersion {
		return ErrContract
	}
	switch shell.Freshness {
	case FreshnessCurrent, FreshnessStale, FreshnessUnknown:
	default:
		return ErrContract
	}
	// observed_at must be a valid RFC3339 instant expressed in UTC (Z or +00:00).
	t, err := time.Parse(time.RFC3339, shell.ObservedAt)
	if err != nil {
		return ErrContract
	}
	if _, offset := t.Zone(); offset != 0 {
		return ErrContract
	}
	if len(shell.Data) == 0 || string(shell.Data) == "null" {
		return ErrContract
	}
	if err := json.Unmarshal(shell.Data, data); err != nil {
		return ErrMalformed
	}
	return nil
}

// DecodeEnvelope is the exported form used by the client package.
func DecodeEnvelope(body []byte, data any) *SafeError { return decodeEnvelope(body, data) }

// DecodeErrorEnvelope reads only the code/retriable from a non-200 error body.
// A malformed error body falls back to the status-based mapping supplied by
// the caller so the upstream message is never surfaced.
func DecodeErrorEnvelope(body []byte, statusFallback *SafeError) *SafeError {
	var env ErrorEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.APIVersion != APIVersion || env.Error.Code == "" {
		return statusFallback
	}
	if mapped := FromWireCode(env.Error.Code, env.Error.Retriable); mapped != nil {
		return mapped
	}
	// Unrecognized or absent wire code: trust the HTTP status. Never echo the
	// upstream message.
	return statusFallback
}

// DescribeErr converts a SafeError into a fixed, non-sensitive message for the
// text content block. No upstream text is ever included.
func DescribeErr(e *SafeError) string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

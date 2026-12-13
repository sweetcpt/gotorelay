// Package mcpaction defines the bounded, typed contract for local MCP actions.
// It has no dependency on HTTP, the operations dashboard, or external services.
package mcpaction

import (
	"context"
	"errors"
	"regexp"
	"time"
)

const (
	PolicyVersion   = "local-actions-v1"
	RiskManagement  = "management"
	RiskDelivery    = "may_deliver"
	RiskProbe       = "probe"
	ScopeRedeliver  = "write:tasks:redeliver"
	ScopeResolve    = "write:tasks:resolve"
	ScopeTask       = "write:tasks"
	ScopeMonitor    = "write:monitor"
	ScopeRecording  = "write:recording"
	ScopeConfig     = "write:config"
	ScopeProbe      = "write:probe"
	ScopeOperations = "read:operations"
)

var (
	ErrInvalid       = errors.New("invalid action arguments")
	ErrForbidden     = errors.New("action or object not permitted")
	ErrMissing       = errors.New("object not found")
	ErrConflict      = errors.New("action plan or idempotency conflict")
	ErrUnavailable   = errors.New("action dependency unavailable")
	ErrUnsupported   = errors.New("action unsupported")
	ErrSourceMissing = errors.New("retained source missing or unsafe")
	ErrBlocked       = errors.New("action blocked by business policy")
	ErrUncertain     = errors.New("operation outcome uncertain")
)

// Request contains only typed business inputs. Each action accepts an explicit
// subset of these fields and rejects all others. Object aliases come from reads.
// Never add raw configuration, commands, credentials, headers, or file paths.
type Request struct {
	Action             string   `json:"action"`
	Object             string   `json:"object,omitempty"`
	Related            string   `json:"related,omitempty"`
	Name               string   `json:"name,omitempty"`
	Platform           string   `json:"platform,omitempty"`
	PublicID           string   `json:"public_id,omitempty"`
	URL                string   `json:"url,omitempty"`
	Enabled            *bool    `json:"enabled,omitempty"`
	Number             *int     `json:"number,omitempty"`
	Number2            *int     `json:"number2,omitempty"`
	PreviousGeneration *int64   `json:"previous_generation,omitempty"`
	NextGeneration     *int64   `json:"next_generation,omitempty"`
	NoOrphanVerified   *bool    `json:"no_orphan_verified,omitempty"`
	Values             []string `json:"values,omitempty"`
	Targets            []string `json:"targets,omitempty"`
	Required           *bool    `json:"required,omitempty"`
}

// Change is a safe human-facing diff: never raw serialized store records.
type Change struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}
type Target struct {
	Alias       string `json:"alias"`
	Platform    string `json:"platform"`
	DisplayName string `json:"display_name,omitempty"`
	Required    bool   `json:"required"`
}
type Plan struct {
	Action           string   `json:"action"`
	Object           string   `json:"object"`
	Scope            string   `json:"scope"`
	Risk             string   `json:"risk"`
	Revision         string   `json:"revision"`
	Changes          []Change `json:"changes"`
	Targets          []Target `json:"targets"`
	Effect           string   `json:"effect"`
	RequiresApproval bool     `json:"requires_approval"`
	PolicyVersion    string   `json:"policy_version"`
}

// ScanEvidence records observed items and durable acceptance, not delivery.
// Missing Discovered means enumeration was not verified. Child IDs are
// bounded separately; partial accounting must never imply a complete scan.
type ScanEvidence struct {
	Discovered       *int     `json:"discovered,omitempty"`
	Accepted         int      `json:"accepted"`
	Skipped          int      `json:"skipped"`
	Failed           int      `json:"failed"`
	CountsComplete   bool     `json:"counts_complete"`
	TaskIDs          []string `json:"task_ids"`
	TaskIDsTruncated bool     `json:"task_ids_truncated"`
}

var scanChildID = regexp.MustCompile(`^(legacy-social-get-|source-forward-)[0-9a-f]{32}$`)

func (s *ScanEvidence) Valid() bool {
	if s == nil {
		return true
	}
	for _, count := range []int{s.Accepted, s.Skipped, s.Failed} {
		if count < 0 || count > 1000000 {
			return false
		}
	}
	total := s.Accepted + s.Skipped + s.Failed
	if s.Discovered == nil {
		if s.CountsComplete {
			return false
		}
	} else if *s.Discovered < total || *s.Discovered > 1000000 ||
		s.CountsComplete != (*s.Discovered == total) {
		return false
	}
	if len(s.TaskIDs) > 256 || (s.TaskIDsTruncated && len(s.TaskIDs) != 256) {
		return false
	}
	seen := make(map[string]bool, len(s.TaskIDs))
	for _, id := range s.TaskIDs {
		if !scanChildID.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// Outcome describes actual local business evidence, not promised remote success.
// Succeeded means this operation's own verified effect; queued is accepted work.
type Outcome struct {
	AuthorizationState         string        `json:"authorization_state,omitempty"`
	LiveState                  string        `json:"live_state,omitempty"`
	TaskStatus                 string        `json:"task_status,omitempty"`
	QueueState                 string        `json:"queue_state,omitempty"`
	DoneDeliveries             int           `json:"done_deliveries,omitempty"`
	FailedDeliveries           int           `json:"failed_deliveries,omitempty"`
	UncertainDeliveries        int           `json:"uncertain_deliveries,omitempty"`
	PendingDeliveries          int           `json:"pending_deliveries,omitempty"`
	RequiredDeliveriesComplete *bool         `json:"required_deliveries_complete,omitempty"`
	BusinessUpdatedAt          time.Time     `json:"business_updated_at,omitempty"`
	BusinessFinishedAt         time.Time     `json:"business_finished_at,omitempty"`
	BusinessStartedAt          *time.Time    `json:"business_started_at,omitempty"`
	Scan                       *ScanEvidence `json:"scan,omitempty"`

	State         string    `json:"state"`
	TaskID        string    `json:"task_id,omitempty"`
	Object        string    `json:"object,omitempty"`
	Evidence      string    `json:"evidence,omitempty"`
	Applied       *bool     `json:"applied,omitempty"`
	Retryable     bool      `json:"retryable"`
	NextAllowedAt time.Time `json:"next_allowed_at,omitempty"`
	Handled       int       `json:"handled,omitempty"`
	Baseline      int       `json:"baseline,omitempty"`
	ErrorCode     string    `json:"error_code,omitempty"`
}

// Backend must be pure during Preview. Apply must atomically validate the
// approved revision at the business store or use a safe existing atomic gate.
// operationID is the stable idempotency identity for business task creation.
type Backend interface {
	Preview(context.Context, Request) (Plan, error)
	Apply(context.Context, Request, Plan, string) (Outcome, error)
}

// For queued work, Observe may re-read the existing business record without
// causing side effects. No blind replay on unavailable outcome.
type Observer interface {
	Observe(context.Context, Outcome) (Outcome, error)
}

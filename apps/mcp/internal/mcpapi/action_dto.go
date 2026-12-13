package mcpapi

// Typed local operation wire contract. No owner approval endpoint or secret.

type ActionRequest struct {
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

type ActionChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type ActionTarget struct {
	Alias       string `json:"alias"`
	Platform    string `json:"platform"`
	DisplayName string `json:"display_name,omitempty"`
	Required    bool   `json:"required"`
}

type ActionPlan struct {
	Action           string         `json:"action"`
	Object           string         `json:"object"`
	Scope            string         `json:"scope"`
	Risk             string         `json:"risk"`
	Revision         string         `json:"revision"`
	Changes          []ActionChange `json:"changes"`
	Targets          []ActionTarget `json:"targets"`
	Effect           string         `json:"effect"`
	RequiresApproval bool           `json:"requires_approval"`
	PolicyVersion    string         `json:"policy_version"`
}

type ActionScanEvidence struct {
	Discovered       *int     `json:"discovered,omitempty"`
	Accepted         int      `json:"accepted"`
	Skipped          int      `json:"skipped"`
	Failed           int      `json:"failed"`
	CountsComplete   bool     `json:"counts_complete"`
	TaskIDs          []string `json:"task_ids"`
	TaskIDsTruncated bool     `json:"task_ids_truncated"`
}

type ActionOutcome struct {
	AuthorizationState         string              `json:"authorization_state,omitempty"`
	LiveState                  string              `json:"live_state,omitempty"`
	TaskStatus                 string              `json:"task_status,omitempty"`
	QueueState                 string              `json:"queue_state,omitempty"`
	DoneDeliveries             int                 `json:"done_deliveries,omitempty"`
	FailedDeliveries           int                 `json:"failed_deliveries,omitempty"`
	UncertainDeliveries        int                 `json:"uncertain_deliveries,omitempty"`
	PendingDeliveries          int                 `json:"pending_deliveries,omitempty"`
	RequiredDeliveriesComplete *bool               `json:"required_deliveries_complete,omitempty"`
	BusinessUpdatedAt          string              `json:"business_updated_at,omitempty"`
	BusinessFinishedAt         string              `json:"business_finished_at,omitempty"`
	BusinessStartedAt          *string             `json:"business_started_at,omitempty"`
	Scan                       *ActionScanEvidence `json:"scan,omitempty"`

	State         string `json:"state"`
	TaskID        string `json:"task_id,omitempty"`
	Object        string `json:"object,omitempty"`
	Evidence      string `json:"evidence,omitempty"`
	Applied       *bool  `json:"applied,omitempty"`
	Retryable     bool   `json:"retryable"`
	NextAllowedAt string `json:"next_allowed_at,omitempty"`
	Handled       int    `json:"handled,omitempty"`
	Baseline      int    `json:"baseline,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
}

type ActionDefinition struct {
	Action        string   `json:"action"`
	Scope         string   `json:"scope"`
	Risk          string   `json:"risk"`
	Fields        []string `json:"fields"`
	DirectAllowed bool     `json:"direct_allowed"`
}

type ActionCapability struct {
	MediaPlatforms []string `json:"media_platforms,omitempty"`
	ActionDefinition
	Objects          []string `json:"objects"`
	Related          []string `json:"related"`
	RequiresApproval bool     `json:"requires_approval"`
}

type ActionCapabilities struct {
	Actions        []ActionCapability `json:"actions"`
	PolicyVersion  string             `json:"policy_version"`
	ReadOperations bool               `json:"read_operations"`
}

type Operation struct {
	ID             string         `json:"operation_id"`
	Plan           ActionPlan     `json:"plan"`
	PlanDigest     string         `json:"plan_digest"`
	State          string         `json:"state"`
	Owner          string         `json:"owner"`
	Node           string         `json:"node"`
	Identity       string         `json:"identity"`
	AcceptedAt     string         `json:"accepted_at"`
	ExpiresAt      string         `json:"expires_at"`
	ApprovedAt     *string        `json:"approved_at,omitempty"`
	ApprovalSource string         `json:"approval_source,omitempty"`
	StartedAt      *string        `json:"started_at,omitempty"`
	UpdatedAt      string         `json:"updated_at"`
	FinishedAt     *string        `json:"finished_at,omitempty"`
	Outcome        *ActionOutcome `json:"outcome,omitempty"`
}

type OperationPage struct {
	Items      []Operation `json:"items"`
	NextCursor string      `json:"next_cursor,omitempty"`
	Limit      int         `json:"limit"`
}

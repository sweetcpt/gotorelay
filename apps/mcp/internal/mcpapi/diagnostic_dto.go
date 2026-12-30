package mcpapi

type DiagnosticPage[T any] struct {
	Items          []T      `json:"items"`
	NextCursor     string   `json:"next_cursor,omitempty"`
	Limit          int      `json:"limit"`
	Total          int      `json:"total"`
	Truncated      bool     `json:"truncated"`
	MissingSources []string `json:"missing_sources"`
}

type DiagnosticLogSource struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	Freshness string `json:"freshness"`
	Detail    string `json:"detail,omitempty"`
}

type DiagnosticLogEntry struct {
	At             string `json:"at"`
	EventID        string `json:"event_id"`
	CorrelationID  string `json:"correlation_id"`
	Source         string `json:"source"`
	Module         string `json:"module"`
	Stage          string `json:"stage,omitempty"`
	Level          string `json:"level"`
	Status         string `json:"status"`
	Platform       string `json:"platform,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	SourceAlias    string `json:"source_alias,omitempty"`
	OperationID    string `json:"operation_id,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
	ErrorCategory  string `json:"error_category,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Retryable      bool   `json:"retryable"`
	RuntimeCommit  string `json:"runtime_commit"`
	ReleaseID      string `json:"release_id"`
	ArtifactSHA256 string `json:"artifact_sha256"`
}

type DiagnosticErrorBucket struct {
	ErrorCode string `json:"error_code"`
	Module    string `json:"module"`
	Stage     string `json:"stage,omitempty"`
	Count     int    `json:"count"`
	FirstAt   string `json:"first_at"`
	LastAt    string `json:"last_at"`
}

type DiagnosticFact struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Diagnosis struct {
	Kind             string               `json:"kind"`
	Subject          string               `json:"subject"`
	Status           string               `json:"status"`
	CorrelationID    string               `json:"correlation_id"`
	ObservedAt       string               `json:"observed_at"`
	EvidenceComplete bool                 `json:"evidence_complete"`
	Facts            []DiagnosticFact     `json:"facts"`
	PossibleCauses   []string             `json:"possible_causes"`
	SuggestedChecks  []string             `json:"suggested_checks"`
	Related          []DiagnosticLogEntry `json:"related"`
	Missing          []string             `json:"missing,omitempty"`
}

type ComponentVersion struct {
	Component       string `json:"component"`
	ParentComponent string `json:"parent_component,omitempty"`
	State           string `json:"state"`
	Version         string `json:"version"`
	Commit          string `json:"commit"`
	Modified        *bool  `json:"modified,omitempty"`
	ReleaseID       string `json:"release_id"`
	ArtifactSHA256  string `json:"artifact_sha256"`
	Source          string `json:"source"`
	ObservedAt      string `json:"observed_at"`
}

type ReleaseStatus struct {
	State          string             `json:"state"`
	Version        string             `json:"version"`
	RuntimeCommit  string             `json:"runtime_commit"`
	ReleaseID      string             `json:"release_id"`
	ArtifactSHA256 string             `json:"artifact_sha256"`
	ManifestState  string             `json:"manifest_state"`
	Components     []ComponentVersion `json:"components"`
	Missing        []string           `json:"missing"`
	ObservedAt     string             `json:"observed_at"`
}

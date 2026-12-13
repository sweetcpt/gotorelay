package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ArtifactState is the durable lifecycle of one media artifact.
type ArtifactState string

const (
	ArtifactCreating    ArtifactState = "creating"
	ArtifactVerifying   ArtifactState = "verifying"
	ArtifactReady       ArtifactState = "ready"
	ArtifactQuarantined ArtifactState = "quarantined"
	ArtifactRetained    ArtifactState = "retained"
	ArtifactDeleting    ArtifactState = "deleting"
	ArtifactDeleted     ArtifactState = "deleted"
)

// DeletePolicy explains which component may delete an artifact.
type DeletePolicy string

const (
	DeleteNever           DeletePolicy = "never"
	DeleteAfterRetention  DeletePolicy = "after_retention"
	DeleteByExternalOwner DeletePolicy = "external_owner"
)

// MediaInfo stores bounded ffprobe-derived metadata. Fields are optional so old
// ledger records remain readable and metadata collection can be asynchronous.
type MediaInfo struct {
	Container  string  `json:"container,omitempty"`
	VideoCodec string  `json:"video_codec,omitempty"`
	AudioCodec string  `json:"audio_codec,omitempty"`
	Duration   float64 `json:"duration_seconds,omitempty"`
	Width      int     `json:"width,omitempty"`
	Height     int     `json:"height,omitempty"`
}

// ArtifactEvent is an append-only lifecycle audit entry. It deliberately omits
// paths, request payloads and credentials.
type ArtifactEvent struct {
	At     time.Time     `json:"at"`
	From   ArtifactState `json:"from,omitempty"`
	To     ArtifactState `json:"to"`
	Action string        `json:"action,omitempty"`
	Reason string        `json:"reason,omitempty"`
}

// ArtifactRef is the durable file identity used by cleanup and producer file
// disposition. Path is persisted in the private ledger but is never returned
// by the public task API.
type ArtifactRef struct {
	ID           string          `json:"id"`
	Path         string          `json:"path"`
	Owner        SourceOwnership `json:"owner"`
	State        ArtifactState   `json:"state"`
	SizeBytes    int64           `json:"size_bytes,omitempty"`
	SHA256       string          `json:"sha256,omitempty"`
	Media        MediaInfo       `json:"media,omitempty"`
	RetainUntil  time.Time       `json:"retain_until,omitempty"`
	DeletePolicy DeletePolicy    `json:"delete_policy"`
	LastError    string          `json:"last_error,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	Events       []ArtifactEvent `json:"events,omitempty"`
}

func artifactID(path string, owner SourceOwnership) string {
	clean := filepath.Clean(strings.TrimSpace(path))
	sum := sha256.Sum256([]byte(string(owner) + "\x00" + clean))
	return "artifact-" + hex.EncodeToString(sum[:12])
}

func defaultArtifactState(record Record) ArtifactState {
	switch record.Status {
	case StatusDownloading:
		return ArtifactCreating
	case StatusUploading:
		return ArtifactReady
	case StatusDone, StatusFailed, StatusCleanupPending:
		return ArtifactRetained
	case StatusCleaned:
		// An old task-level flag with no delivery evidence cannot prove that
		// its files were reclaimed either. Explicit artifact events still win.
		if record.UncertainDeliveryCount() > 0 {
			return ArtifactRetained
		}
		return ArtifactDeleted
	default:
		return ArtifactReady
	}
}

func defaultDeletePolicy(owner SourceOwnership) DeletePolicy {
	if owner == SourceOwnedByTGBot {
		return DeleteAfterRetention
	}
	return DeleteByExternalOwner
}

// normalizeArtifacts backfills old ArtifactPaths while preserving explicit
// lifecycle states and audit events already present in newer ledger records.
func normalizeArtifacts(record Record) []ArtifactRef {
	owner := record.EffectiveSourceOwnership()
	now := record.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	paths := append([]string(nil), record.ArtifactPaths...)
	if len(paths) == 0 && record.Task.Kind == KindForward {
		paths = append(paths, record.Task.MediaPaths...)
	}
	existing := make(map[string]ArtifactRef, len(record.Artifacts))
	for _, artifact := range record.Artifacts {
		path := strings.TrimSpace(artifact.Path)
		if path == "" {
			continue
		}
		artifact.Path = filepath.Clean(path)
		if artifact.ID == "" {
			artifact.ID = artifactID(artifact.Path, firstOwnership(artifact.Owner, owner))
		}
		if artifact.Owner == "" {
			artifact.Owner = owner
		}
		if artifact.State == "" {
			artifact.State = defaultArtifactState(record)
		}
		if artifact.DeletePolicy == "" {
			artifact.DeletePolicy = defaultDeletePolicy(artifact.Owner)
		}
		if artifact.CreatedAt.IsZero() {
			artifact.CreatedAt = now
		}
		if artifact.UpdatedAt.IsZero() {
			artifact.UpdatedAt = artifact.CreatedAt
		}
		artifact.Events = cloneArtifactEvents(artifact.Events)
		existing[artifact.Path] = artifact
	}
	for _, raw := range paths {
		path := filepath.Clean(strings.TrimSpace(raw))
		if path == "." || path == "" {
			continue
		}
		if _, ok := existing[path]; ok {
			continue
		}
		state := defaultArtifactState(record)
		var sizeBytes int64
		var shaSum string
		if record.P3 != nil && len(paths) == 1 && (record.P3.Artifact.SizeBytes > 0 || strings.TrimSpace(record.P3.Artifact.SHA256) != "") {
			sizeBytes = record.P3.Artifact.SizeBytes
			shaSum = strings.ToLower(strings.TrimSpace(record.P3.Artifact.SHA256))
		} else if record.Task.ProducerID == ShowroomBilibiliProducer && len(paths) == 1 && ValidSourceSHA256(record.Task.Source.ContentID) {
			shaSum = strings.ToLower(strings.TrimSpace(record.Task.Source.ContentID))
		}
		artifact := ArtifactRef{
			ID:           artifactID(path, owner),
			Path:         path,
			Owner:        owner,
			State:        state,
			SizeBytes:    sizeBytes,
			SHA256:       shaSum,
			RetainUntil:  record.CleanupAfter,
			DeletePolicy: defaultDeletePolicy(owner),
			CreatedAt:    now,
			UpdatedAt:    now,
			Events: []ArtifactEvent{{
				At: now, To: state, Action: "discovered", Reason: "ledger_backfill",
			}},
		}
		existing[path] = artifact
	}
	out := make([]ArtifactRef, 0, len(existing))
	for _, artifact := range existing {
		if artifact.Owner == SourceOwnedByTGBot && artifact.RetainUntil.IsZero() && !record.CleanupAfter.IsZero() {
			artifact.RetainUntil = record.CleanupAfter
		}
		out = append(out, artifact)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func firstOwnership(values ...SourceOwnership) SourceOwnership {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return SourceOwnedExternal
}

func cloneArtifacts(values []ArtifactRef) []ArtifactRef {
	out := append([]ArtifactRef(nil), values...)
	for i := range out {
		out[i].Events = cloneArtifactEvents(out[i].Events)
	}
	return out
}

func cloneArtifactEvents(values []ArtifactEvent) []ArtifactEvent {
	return append([]ArtifactEvent(nil), values...)
}

func artifactPaths(values []ArtifactRef) []string {
	out := make([]string, 0, len(values))
	for _, artifact := range values {
		if artifact.Path != "" && artifact.State != ArtifactDeleted {
			out = append(out, artifact.Path)
		}
	}
	return out
}

// TransitionArtifacts records a lifecycle change for all matching paths.
func (record *Record) TransitionArtifacts(paths []string, to ArtifactState, action, reason string, now time.Time) {
	if record == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	record.Artifacts = normalizeArtifacts(*record)
	wanted := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		wanted[filepath.Clean(strings.TrimSpace(path))] = struct{}{}
	}
	for i := range record.Artifacts {
		artifact := &record.Artifacts[i]
		if len(wanted) > 0 {
			if _, ok := wanted[artifact.Path]; !ok {
				continue
			}
		}
		from := artifact.State
		artifact.State = to
		artifact.UpdatedAt = now
		artifact.LastError = ""
		artifact.Events = append(artifact.Events, ArtifactEvent{At: now, From: from, To: to, Action: strings.TrimSpace(action), Reason: strings.TrimSpace(reason)})
	}
	record.ArtifactPaths = artifactPaths(record.Artifacts)
}

func (record Record) hasQuarantinedArtifact() bool {
	for _, artifact := range normalizeArtifacts(record) {
		if artifact.State == ArtifactQuarantined {
			return true
		}
	}
	return false
}

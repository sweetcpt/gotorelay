package tasks

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const P3SchemaVersion = 1

// p3RetentionWindow is how long a finished recording's artifact is kept before
// the janitor may reclaim it. It doubles as the deadline after which an optional
// target that never ran is skipped, so it is started from the route rather than
// from any single platform's success.
const p3RetentionWindow = 2 * time.Hour

// WarningNoDeliveryTarget marks a recording whose route contained no configured
// delivery target at all. It is reported on a done record on purpose: the
// artifact is safe, but nothing was published, and that has to be visible
// instead of looking like a successful upload or hanging forever.
const WarningNoDeliveryTarget = "no_delivery_target"

type Platform string

const (
	PlatformTelegram Platform = "telegram"
	PlatformBilibili Platform = "bilibili"
	PlatformAcfun    Platform = "acfun"
	PlatformOpenList Platform = "openlist"
)

type RouteMode string

const (
	RouteSerial   RouteMode = "serial"
	RouteParallel RouteMode = "parallel"
)

type P3State string

const (
	P3Detected      P3State = "detected"
	P3Recording     P3State = "recording"
	P3FileReady     P3State = "file_ready"
	P3Waiting       P3State = "waiting"
	P3Uploading     P3State = "uploading"
	P3Success       P3State = "success"
	P3Failed        P3State = "failed"
	P3Uncertain     P3State = "uncertain"
	P3Retention     P3State = "retention"
	P3Cleaned       P3State = "cleaned"
	SourceDetected  P3State = P3Detected
	SourceRecording P3State = P3Recording
	SourceFileReady P3State = P3FileReady
)

const (
	DeliveryFailure DeliveryStatus = DeliveryFailed
)

type DeliverySpec struct {
	ID         string   `json:"id"`
	Platform   Platform `json:"platform"`
	AccountID  string   `json:"account_id,omitempty"`
	Required   bool     `json:"required"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Configured bool     `json:"configured"`
	RemoteDir  string   `json:"remote_dir,omitempty"`
	SeasonID   string   `json:"season_id,omitempty"`
}

type RouteSnapshot struct {
	Version           int            `json:"version"`
	Mode              RouteMode      `json:"mode"`
	Deliveries        []DeliverySpec `json:"deliveries"`
	TitleTemplate     string         `json:"title_template,omitempty"`
	Tags              []string       `json:"tags,omitempty"`
	Partition         int            `json:"partition,omitempty"`
	Description       string         `json:"description,omitempty"`
	SourceURL         string         `json:"source_url,omitempty"`
	PersonID          string         `json:"person_id,omitempty"`
	SourceDisplayName string         `json:"source_display_name,omitempty"`
	Copyright         int            `json:"copyright,omitempty"`
	BilibiliDTime     int            `json:"bilibili_dtime,omitempty"`
	BilibiliLine      string         `json:"bilibili_line,omitempty"`
	BilibiliSubmit    string         `json:"bilibili_submit,omitempty"`
	BilibiliDynamic   string         `json:"bilibili_dynamic,omitempty"`
	BilibiliNoReprint bool           `json:"bilibili_no_reprint,omitempty"`
}

type RecordingInput struct {
	ID         string
	RoomKey    string
	RoomName   string
	GroupName  string
	FileName   string
	RecordedAt time.Time
	Route      RouteSnapshot
}

type RecordingEvent struct {
	ID        string    `json:"event_id"`
	State     P3State   `json:"state"`
	At        time.Time `json:"at"`
	FileName  string    `json:"file_name,omitempty"`
	SizeBytes int64     `json:"size_bytes,omitempty"`
	SHA256    string    `json:"sha256,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type ArtifactMetadata struct {
	FileName  string `json:"file_name,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

type P3Record struct {
	SchemaVersion  int              `json:"schema_version"`
	RecordingID    string           `json:"recording_id"`
	RoomKey        string           `json:"room_key"`
	RoomName       string           `json:"room_name,omitempty"`
	GroupName      string           `json:"group_name,omitempty"`
	SourceState    P3State          `json:"source_state"`
	State          P3State          `json:"state"`
	Artifact       ArtifactMetadata `json:"artifact,omitempty"`
	Route          RouteSnapshot    `json:"route"`
	Deliveries     []Delivery       `json:"deliveries"`
	Events         []RecordingEvent `json:"events,omitempty"`
	EventIDs       []string         `json:"event_ids,omitempty"`
	RetentionUntil time.Time        `json:"retention_until,omitempty"`
}

func DefaultRouteSnapshot() RouteSnapshot {
	return RouteSnapshot{
		Version: P3SchemaVersion,
		Mode:    RouteSerial,
		Deliveries: []DeliverySpec{
			{ID: "telegram:main", Platform: PlatformTelegram, AccountID: "main", Required: true, Configured: true},
			{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", DependsOn: []string{"telegram:main"}, Configured: true},
			{ID: "acfun:disabled", Platform: PlatformAcfun, AccountID: "default", Configured: false},
			{ID: "openlist:disabled", Platform: PlatformOpenList, AccountID: "default", Configured: false},
		},
	}
}

func NewRecordingRecord(input RecordingInput) Record {
	now := input.RecordedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if input.Route.Version == 0 && len(input.Route.Deliveries) == 0 {
		input.Route = DefaultRouteSnapshot()
	}
	if input.Route.Mode == "" {
		input.Route.Mode = RouteSerial
	}
	if input.Route.Version == 0 {
		input.Route.Version = P3SchemaVersion
	}
	p3 := &P3Record{
		SchemaVersion: P3SchemaVersion,
		RecordingID:   strings.TrimSpace(input.ID),
		RoomKey:       strings.TrimSpace(input.RoomKey),
		RoomName:      strings.TrimSpace(input.RoomName),
		GroupName:     strings.TrimSpace(input.GroupName),
		SourceState:   P3Detected,
		State:         P3Detected,
		Artifact:      ArtifactMetadata{FileName: strings.TrimSpace(input.FileName)},
		Route:         cloneRouteSnapshot(input.Route),
		Deliveries:    deliveriesFromSpecs(input.Route.Deliveries),
	}
	task := Task{ID: p3.RecordingID, Kind: KindRecording, Status: StatusPending, CreatedAt: now, UpdatedAt: now}
	return Record{ID: p3.RecordingID, Entry: "showroom", Source: "showroom:" + p3.RoomKey, Status: StatusPending, ManagedByTGBot: false, CreatedAt: now, UpdatedAt: now, Task: task, P3: p3}
}

func RenderRecordingTitle(template string, input RecordingInput, limit int) string {
	if strings.TrimSpace(template) == "" {
		template = "【{room_name}】SHOWROOM {recorded_at}"
	}
	recordedAt := input.RecordedAt
	if recordedAt.IsZero() {
		recordedAt = time.Now().UTC()
	}
	values := map[string]string{
		"room_name":   input.RoomName,
		"group_name":  input.GroupName,
		"recorded_at": recordedAt.Format("2006-01-02 15:04:05"),
		"room_key":    input.RoomKey,
		"title":       recordedAt.Format("2006-01-02 15:04:05"),
	}
	for key, value := range values {
		template = strings.ReplaceAll(template, "{"+key+"}", value)
	}
	template = strings.Join(strings.Fields(template), " ")
	if limit > 0 && len([]rune(template)) > limit {
		template = string([]rune(template)[:limit])
	}
	return template
}

func (l *Ledger) ApplyRecordingEvent(id string, event RecordingEvent) (Record, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" || strings.TrimSpace(event.ID) == "" {
		return Record{}, false, errors.New("recording and event ids are required")
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	if event.State != SourceDetected && event.State != SourceRecording && event.State != SourceFileReady {
		return Record{}, false, fmt.Errorf("invalid recording source state %q", event.State)
	}
	var applied bool
	var transitionErr error
	record, err := l.Update(id, func(record *Record) {
		if record.P3 == nil {
			return
		}
		for _, seen := range record.P3.EventIDs {
			if seen == event.ID {
				return
			}
		}
		if record.P3.SourceState == P3Cleaned {
			transitionErr = errors.New("recording is already cleaned")
			return
		}
		if !validSourceTransition(record.P3.SourceState, event.State) {
			transitionErr = fmt.Errorf("invalid recording source transition %q -> %q", record.P3.SourceState, event.State)
			return
		}
		applied = true
		record.P3.EventIDs = append(record.P3.EventIDs, event.ID)
		record.P3.Events = append(record.P3.Events, event)
		record.P3.SourceState = event.State
		if event.FileName != "" {
			record.P3.Artifact.FileName = event.FileName
		}
		if event.SizeBytes > 0 {
			record.P3.Artifact.SizeBytes = event.SizeBytes
		}
		if event.SHA256 != "" {
			record.P3.Artifact.SHA256 = event.SHA256
		}
		if event.State == P3FileReady {
			record.P3.State = P3FileReady
		}
		refreshP3Record(record.P3, record, event.At)
	})
	if err != nil {
		return Record{}, false, err
	}
	if transitionErr != nil {
		return record, false, transitionErr
	}
	return record, applied, nil
}

func (l *Ledger) ClaimRecordingDelivery(recordID, deliveryID, worker string, now time.Time, lease time.Duration) (Record, Delivery, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	worker = strings.TrimSpace(worker)
	if worker == "" {
		return Record{}, Delivery{}, errors.New("worker id is required")
	}
	if lease <= 0 || lease > 24*time.Hour {
		return Record{}, Delivery{}, errors.New("lease must be between 1 second and 24 hours")
	}
	var claimed Delivery
	record, err := l.Update(recordID, func(record *Record) {
		if record.P3 == nil {
			return
		}
		// A claim starts an upload attempt, so the artifact has to exist first.
		// A route with only optional targets has no required obligation holding
		// the record back, which is exactly why the guard has to live here: the
		// source state is the only proof that there is a file to upload. A
		// cleaned record is rejected by the same comparison.
		if record.P3.SourceState != P3FileReady {
			return
		}
		for i := range record.P3.Deliveries {
			delivery := &record.P3.Deliveries[i]
			if delivery.ID() != deliveryID {
				continue
			}
			if !deliveryConfigured(delivery) || !dependenciesComplete(record.P3.Deliveries, delivery.DependsOn) {
				return
			}
			if delivery.Status == DeliverySuccess || delivery.Status == DeliverySkipped || delivery.Status == DeliveryUncertain {
				return
			}
			if delivery.Status == DeliveryUploading && delivery.LeaseUntil.After(now) {
				return
			}
			delivery.Status = DeliveryUploading
			delivery.Attempts++
			delivery.LeaseID = strings.TrimSpace(worker)
			delivery.LeaseUntil = now.Add(lease)
			delivery.UpdatedAt = now
			claimed = *delivery
			refreshP3Record(record.P3, record, now)
		}
	})
	if err != nil {
		return Record{}, Delivery{}, err
	}
	if claimed.ID() == "" {
		return Record{}, Delivery{}, fmt.Errorf("delivery %q is not claimable", deliveryID)
	}
	return record, claimed, nil
}

func (l *Ledger) CompleteRecordingDelivery(recordID, deliveryID, worker string, outcome DeliveryStatus, externalID, externalURL, message string, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	worker = strings.TrimSpace(worker)
	if worker == "" {
		return Record{}, errors.New("worker id is required")
	}
	if outcome != DeliverySuccess && outcome != DeliveryFailure && outcome != DeliveryUncertain {
		return Record{}, fmt.Errorf("invalid delivery outcome %q", outcome)
	}
	found := false
	var leaseErr error
	record, err := l.Update(recordID, func(record *Record) {
		if record.P3 == nil {
			return
		}
		for i := range record.P3.Deliveries {
			delivery := &record.P3.Deliveries[i]
			if delivery.ID() != deliveryID {
				continue
			}
			found = true
			if delivery.Status != DeliveryUploading || delivery.LeaseID != worker || !delivery.LeaseUntil.After(now) {
				leaseErr = fmt.Errorf("delivery %q lease rejected", deliveryID)
				return
			}
			switch outcome {
			case DeliverySuccess:
				delivery.Status = DeliverySuccess
			case DeliveryFailure:
				delivery.Status = DeliveryFailed
			case DeliveryUncertain:
				delivery.Status = DeliveryUncertain
			}
			delivery.Error = strings.TrimSpace(message)
			delivery.ExternalID = strings.TrimSpace(externalID)
			delivery.ExternalURL = strings.TrimSpace(externalURL)
			delivery.LeaseID = ""
			delivery.LeaseUntil = time.Time{}
			delivery.UpdatedAt = now
			refreshP3Record(record.P3, record, now)
			return
		}
	})
	if err != nil {
		return Record{}, err
	}
	if !found {
		return Record{}, fmt.Errorf("delivery %q not found", deliveryID)
	}
	if leaseErr != nil {
		return Record{}, leaseErr
	}
	return record, nil
}

func (l *Ledger) HeartbeatRecordingDelivery(recordID, deliveryID, worker string, now time.Time, lease time.Duration) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	found := false
	record, err := l.Update(recordID, func(record *Record) {
		if record.P3 == nil {
			return
		}
		for i := range record.P3.Deliveries {
			delivery := &record.P3.Deliveries[i]
			// An expired lease is already gone, so a heartbeat must not be able
			// to renew it: that would let a worker that lost its lease keep an
			// upload alive without ever going back through claim, and it would
			// contradict CompleteRecordingDelivery, which refuses the same
			// lease. The owner has to reclaim (or be taken over) instead.
			if delivery.ID() == deliveryID && delivery.Status == DeliveryUploading &&
				delivery.LeaseID == strings.TrimSpace(worker) && delivery.LeaseUntil.After(now) {
				found = true
				delivery.LeaseUntil = now.Add(lease)
				delivery.UpdatedAt = now
				return
			}
		}
	})
	if err != nil {
		return Record{}, err
	}
	if !found {
		return Record{}, fmt.Errorf("delivery %q heartbeat rejected", deliveryID)
	}
	return record, nil
}

func (l *Ledger) ExpireRecordingDeliveries(recordID string, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return l.Update(recordID, func(record *Record) {
		if record.P3 == nil || record.P3.RetentionUntil.IsZero() || record.P3.RetentionUntil.After(now) {
			return
		}
		for i := range record.P3.Deliveries {
			delivery := &record.P3.Deliveries[i]
			if delivery.Required {
				// A required target keeps its normal failure, retry and manual
				// handling semantics. Retention expiry never silently drops an
				// obligation the operator asked for.
				continue
			}
			// An upload whose lease is still valid belongs to a live worker and
			// must be allowed to finish, even though the retention window has
			// closed. Only an upload that has lost its lease — expired, or never
			// held one — is abandoned, because nothing will ever complete it.
			expiredUploadLease := delivery.Status == DeliveryUploading &&
				(delivery.LeaseUntil.IsZero() || !delivery.LeaseUntil.After(now))
			claimable := delivery.Status == DeliveryWaiting ||
				delivery.Status == DeliveryUnconfigured ||
				delivery.Status == DeliveryPending
			if !claimable && !expiredUploadLease {
				continue
			}
			delivery.Status = DeliverySkipped
			delivery.Error = "retention_expired"
			// An abandoned worker must not be able to report a result against a
			// delivery it no longer owns, so the dead lease is cleared rather
			// than left behind for a heartbeat to revive.
			delivery.LeaseID = ""
			delivery.LeaseUntil = time.Time{}
			delivery.UpdatedAt = now
		}
		allTerminal := true
		for _, delivery := range record.P3.Deliveries {
			if delivery.Status == DeliveryUploading || (delivery.Required && delivery.Status != DeliverySuccess && delivery.Status != DeliveryDone) {
				allTerminal = false
				break
			}
		}
		if allTerminal {
			record.P3.State = P3Cleaned
			record.P3.SourceState = P3Cleaned
			record.Status = StatusCleaned
		}
		refreshP3Record(record.P3, record, now)
	})
}

func (d Delivery) ID() string {
	if d.TargetID != "" {
		return d.TargetID
	}
	if d.Platform == "" && d.AccountID == "" {
		return ""
	}
	return string(d.Platform) + ":" + d.AccountID
}

func deliveriesFromSpecs(specs []DeliverySpec) []Delivery {
	result := make([]Delivery, 0, len(specs))
	for _, spec := range specs {
		status := DeliveryWaiting
		if !spec.Configured {
			status = DeliveryUnconfigured
		}
		result = append(result, Delivery{TargetID: spec.ID, Platform: spec.Platform, AccountID: spec.AccountID, Required: spec.Required, Status: status, DependsOn: append([]string(nil), spec.DependsOn...), UpdatedAt: time.Now().UTC()})
	}
	return result
}

func deliveryConfigured(delivery *Delivery) bool {
	return delivery.Status != DeliveryUnconfigured && delivery.Status != DeliveryUnselected && delivery.Status != DeliverySkipped
}

func dependenciesComplete(deliveries []Delivery, dependencies []string) bool {
	for _, dependency := range dependencies {
		found := false
		for _, delivery := range deliveries {
			if delivery.ID() == dependency {
				found = true
				if delivery.Status != DeliverySuccess && delivery.Status != DeliveryDone {
					return false
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func refreshP3Record(p3 *P3Record, record *Record, now time.Time) {
	if p3 == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// The retention clock must not start before the artifact exists. A real
	// AccountStore route can have no required delivery at all (Telegram disabled
	// leaves Bilibili-only with Required == false), so starting the clock here
	// would let a long recording expire its own retention window while the file
	// is still being written, and the optional target would be skipped for
	// content that was never available to upload.
	if p3.State == P3Cleaned || p3.SourceState == P3Cleaned {
		p3.State = P3Cleaned
		record.Status = StatusCleaned
		return
	}
	if p3.SourceState != P3FileReady && p3.SourceState != P3Success && p3.SourceState != P3Retention && p3.SourceState != P3Cleaned {
		p3.State = p3.SourceState
		record.Status = statusForP3State(p3.State)
		return
	}
	// The file is ready, so the retention window starts now and runs from the
	// artifact's availability rather than from the recording's start.
	startRetentionClock(p3, now)
	for _, delivery := range p3.Deliveries {
		if delivery.Required && delivery.Status == DeliveryFailed {
			p3.State = P3Failed
			record.Status = StatusFailed
			return
		}
		if delivery.Status == DeliveryUncertain {
			p3.State = P3Uncertain
			record.Status = StatusFailed
			return
		}
	}
	for _, delivery := range p3.Deliveries {
		if delivery.Status == DeliveryUploading {
			p3.State = P3Uploading
			record.Status = StatusUploading
			return
		}
		if delivery.Required && delivery.Status != DeliverySuccess && delivery.Status != DeliveryDone {
			p3.State = P3Waiting
			record.Status = StatusPending
			return
		}
	}

	// The task is only finished once the route has nothing left that could
	// still be claimed.
	if !routeReadyForRetention(p3.Deliveries) {
		p3.State = P3Waiting
		record.Status = StatusPending
		return
	}

	p3.State = P3Retention
	record.Status = StatusDone
	if routeHasNoDeliveryTarget(p3.Deliveries) && strings.TrimSpace(record.Warning) == "" {
		record.Warning = WarningNoDeliveryTarget
	}
}

// startRetentionClock begins the retention window once the route has no pending
// required obligation and nothing is in flight.
//
// Retention is a timer on the artifact, not a delivery outcome, so it is
// deliberately independent of which platform delivered and of the source state.
// Starting it here — rather than on Telegram success — is what lets a
// Bilibili-only, AcFun-only, optional-only or empty route ever finish, and it is
// also the deadline after which an optional target that never ran gets skipped.
func startRetentionClock(p3 *P3Record, now time.Time) {
	if p3 == nil || !p3.RetentionUntil.IsZero() {
		return
	}
	for _, delivery := range p3.Deliveries {
		if delivery.Status == DeliveryUploading {
			return
		}
		if delivery.Required && !deliveryComplete(delivery.Status) {
			return
		}
	}
	p3.RetentionUntil = now.Add(p3RetentionWindow)
}

// routeReadyForRetention reports whether a recording's route has no delivery
// action left to take, which is the only condition under which the recording is
// finished.
//
// Completion is decided by the route as a whole, never by one platform. A route
// with no Telegram target, or with no target at all, is a legitimate
// configuration and must still reach a terminal state rather than waiting
// forever for a delivery that will never exist.
//
// It returns false while a required target is incomplete or anything is in
// flight, and false while an optional target is still claimable — that last
// clause is what stops a route made only of optional targets from completing
// before its upload has had a chance to run. Callers must evaluate permanent
// failure states first: a required failure is a failure, not a completion.
func routeReadyForRetention(deliveries []Delivery) bool {
	for _, delivery := range deliveries {
		if delivery.Status == DeliveryUploading {
			return false
		}
		if delivery.Required {
			if !deliveryComplete(delivery.Status) {
				return false
			}
			continue
		}
		// A waiting optional target whose dependency has already failed can
		// never be claimed, so it must not hold the route open forever.
		if deliveryConfigured(&delivery) && deliveryActive(delivery.Status) && dependenciesComplete(deliveries, delivery.DependsOn) {
			return false
		}
	}
	return true
}

// routeHasNoDeliveryTarget reports whether a route froze no configured target at
// all, so callers can report that outcome explicitly instead of implying a
// successful publication.
func routeHasNoDeliveryTarget(deliveries []Delivery) bool {
	for _, delivery := range deliveries {
		if deliveryConfigured(&delivery) {
			return false
		}
	}
	return true
}

func statusForP3State(state P3State) Status {
	switch state {
	case P3Recording:
		return StatusDownloading
	case P3Uploading:
		return StatusUploading
	case P3Failed, P3Uncertain:
		return StatusFailed
	case P3Retention, P3Success:
		return StatusDone
	case P3Cleaned:
		return StatusCleaned
	default:
		return StatusPending
	}
}

func validP3State(state P3State) bool {
	switch state {
	case P3Detected, P3Recording, P3FileReady, P3Waiting, P3Uploading, P3Success, P3Failed, P3Uncertain, P3Retention, P3Cleaned:
		return true
	default:
		return false
	}
}

func validSourceTransition(current, next P3State) bool {
	if current == next {
		return true
	}
	switch current {
	case P3Detected:
		return next == P3Recording
	case P3Recording:
		return next == P3FileReady
	case P3FileReady:
		return false
	default:
		return false
	}
}

func normalizeP3Record(p3 *P3Record) {
	if p3.SchemaVersion == 0 {
		p3.SchemaVersion = P3SchemaVersion
	}
	p3.Deliveries = cloneDeliveries(p3.Deliveries)
	p3.Route = cloneRouteSnapshot(p3.Route)
}

func cloneP3Record(p3 P3Record) *P3Record {
	normalizeP3Record(&p3)
	p3.Events = append([]RecordingEvent(nil), p3.Events...)
	p3.EventIDs = append([]string(nil), p3.EventIDs...)
	return &p3
}

func cloneRouteSnapshot(route RouteSnapshot) RouteSnapshot {
	route.Deliveries = append([]DeliverySpec(nil), route.Deliveries...)
	for i := range route.Deliveries {
		route.Deliveries[i].DependsOn = append([]string(nil), route.Deliveries[i].DependsOn...)
	}
	route.Tags = append([]string(nil), route.Tags...)
	return route
}

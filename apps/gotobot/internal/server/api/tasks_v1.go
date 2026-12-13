package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"gotobot/internal/scheduler/tasks"
)

const taskAPIVersion = "v1"

var errV1MediaPathNotAllowed = errors.New("media path is not allowed")

type routeMode string

const (
	routeModePlanned          routeMode = "planned"
	routeModeExplicitTarget   routeMode = "explicit_target"
	routeModeShowroomBilibili routeMode = "showroom_bilibili"
	routeModeShowroomOpenList routeMode = "showroom_openlist"
)

type createTaskRequest struct {
	ProducerID       string                `json:"producer_id"`
	ExternalKey      string                `json:"external_key,omitempty"`
	PayloadClass     tasks.PayloadClass    `json:"payload_class,omitempty"`
	SourceOwnership  tasks.SourceOwnership `json:"source_ownership,omitempty"`
	RouteMode        routeMode             `json:"route_mode,omitempty"`
	Target           tasks.Target          `json:"target,omitempty"`
	DeliveryTargetID string                `json:"delivery_target_id,omitempty"`
	URL              string                `json:"url,omitempty"`
	MediaPaths       []string              `json:"media_paths,omitempty"`
	Text             string                `json:"text,omitempty"`
	Source           tasks.RouteSource     `json:"source,omitempty"`
}

type taskDeliveryResponse struct {
	TargetID                 string               `json:"target_id"`
	DisplayName              string               `json:"display_name,omitempty"`
	Platform                 tasks.Platform       `json:"platform,omitempty"`
	AccountID                string               `json:"account_id,omitempty"`
	Required                 bool                 `json:"required"`
	Status                   tasks.DeliveryStatus `json:"status"`
	Attempts                 int                  `json:"attempts,omitempty"`
	ExternalID               string               `json:"external_id,omitempty"`
	ExternalURL              string               `json:"external_url,omitempty"`
	RemotePaths              []string             `json:"remote_paths,omitempty"`
	RemoteState              string               `json:"remote_state,omitempty"`
	ReceiptStrength          string               `json:"receipt_strength,omitempty"`
	BilibiliPublicationState string               `json:"bilibili_publication_state,omitempty"`
	ReceiptVerifiedAt        time.Time            `json:"receipt_verified_at,omitempty"`
	Error                    string               `json:"error,omitempty"`
	UpdatedAt                time.Time            `json:"updated_at,omitempty"`
}

type taskArtifactResponse struct {
	ID           string                `json:"id"`
	Owner        tasks.SourceOwnership `json:"owner"`
	State        tasks.ArtifactState   `json:"state"`
	SizeBytes    int64                 `json:"size_bytes,omitempty"`
	SHA256       string                `json:"sha256,omitempty"`
	Media        tasks.MediaInfo       `json:"media,omitempty"`
	RetainUntil  time.Time             `json:"retain_until,omitempty"`
	DeletePolicy tasks.DeletePolicy    `json:"delete_policy"`
	UpdatedAt    time.Time             `json:"updated_at,omitempty"`
}

type taskQueueResponse struct {
	Backend          string           `json:"backend,omitempty"`
	State            tasks.QueueState `json:"state,omitempty"`
	Generation       uint64           `json:"generation,omitempty"`
	LeaseUntil       time.Time        `json:"lease_until,omitempty"`
	DispatchAttempts int              `json:"dispatch_attempts,omitempty"`
	NextDispatchAt   time.Time        `json:"next_dispatch_at,omitempty"`
	ScheduledAt      time.Time        `json:"scheduled_at,omitempty"`
	EnqueuedAt       time.Time        `json:"enqueued_at,omitempty"`
	StartedAt        time.Time        `json:"started_at,omitempty"`
	FinishedAt       time.Time        `json:"finished_at,omitempty"`
}

type taskResponse struct {
	APIVersion                   string                  `json:"api_version"`
	TaskID                       string                  `json:"task_id"`
	Accepted                     bool                    `json:"accepted,omitempty"`
	Existing                     bool                    `json:"existing,omitempty"`
	Status                       tasks.Status            `json:"status"`
	Origin                       tasks.RecordOrigin      `json:"origin"`
	Terminal                     bool                    `json:"terminal"`
	RequiredDeliveriesComplete   bool                    `json:"required_deliveries_complete"`
	RetryableDeliveriesRemaining bool                    `json:"retryable_deliveries_remaining"`
	Retryable                    bool                    `json:"retryable"`
	FailedDeliveries             int                     `json:"failed_deliveries"`
	UncertainDeliveries          int                     `json:"uncertain_deliveries"`
	PendingDeliveries            int                     `json:"pending_deliveries"`
	ProducerID                   string                  `json:"producer_id,omitempty"`
	ExternalKey                  string                  `json:"external_key,omitempty"`
	PayloadClass                 tasks.PayloadClass      `json:"payload_class,omitempty"`
	SourceOwnership              tasks.SourceOwnership   `json:"source_ownership,omitempty"`
	SourceDisposition            tasks.SourceDisposition `json:"source_disposition,omitempty"`
	Error                        string                  `json:"error,omitempty"`
	Warning                      string                  `json:"warning,omitempty"`
	CreatedAt                    time.Time               `json:"created_at"`
	UpdatedAt                    time.Time               `json:"updated_at"`
	Queue                        taskQueueResponse       `json:"queue"`
	Deliveries                   []taskDeliveryResponse  `json:"deliveries,omitempty"`
	Artifacts                    []taskArtifactResponse  `json:"artifacts,omitempty"`
}

type taskErrorResponse struct {
	APIVersion string `json:"api_version"`
	Error      struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *Server) handleV1TasksCollection(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/tasks" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeV1Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if s.ledger == nil || (s.submitter == nil && s.queue == nil) {
		writeV1Error(w, http.StatusServiceUnavailable, "task_service_unavailable", "task ledger or queue is not configured")
		return
	}

	var request createTaskRequest
	if err := decodeV1JSON(r, &request); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	producerID := strings.TrimSpace(request.ProducerID)
	if err := validateProducerID(producerID); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_producer_id", err.Error())
		return
	}
	headerKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	bodyKey := strings.TrimSpace(request.ExternalKey)
	if headerKey != "" && bodyKey != "" && headerKey != bodyKey {
		writeV1Error(w, http.StatusConflict, "idempotency_key_mismatch", "Idempotency-Key header and external_key body field differ")
		return
	}
	idempotencyKey := headerKey
	if idempotencyKey == "" {
		idempotencyKey = bodyKey
	}
	if err := validateIdempotencyKey(idempotencyKey); err != nil {
		writeV1Error(w, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
		return
	}
	if request.RouteMode == "" {
		request.RouteMode = routeModePlanned
	}
	if request.RouteMode != routeModePlanned && request.RouteMode != routeModeExplicitTarget && request.RouteMode != routeModeShowroomBilibili && request.RouteMode != routeModeShowroomOpenList {
		writeV1Error(w, http.StatusBadRequest, "invalid_route_mode", "unknown route_mode")
		return
	}
	if request.RouteMode == routeModeShowroomBilibili || strings.EqualFold(producerID, tasks.ShowroomBilibiliProducer) {
		if request.RouteMode != routeModeShowroomBilibili || producerID != tasks.ShowroomBilibiliProducer {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_producer", "dedicated producer and route mode must match")
			return
		}
		if !s.showroomBilibiliViaGotoBot || s.token == "" || !requestIsLoopback(r) {
			writeV1Error(w, http.StatusForbidden, "recording_delegation_disabled", "authenticated local Bilibili delegation is disabled")
			return
		}
		if !request.Target.Empty() || request.URL != "" || request.Text != "" || len(request.MediaPaths) != 1 ||
			request.Source.Normalized().Site != "showroom" || request.Source.Normalized().Account == "" ||
			!tasks.ValidSourceSHA256(request.Source.ContentID) {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_payload", "delegation requires one recording, room and source SHA256")
			return
		}
	}
	if request.RouteMode == routeModeShowroomOpenList || strings.EqualFold(producerID, tasks.ShowroomOpenListProducer) {
		if request.RouteMode != routeModeShowroomOpenList || producerID != tasks.ShowroomOpenListProducer {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_producer", "dedicated producer and route mode must match")
			return
		}
		if !s.showroomOpenListViaGotoBot || s.token == "" || !requestIsLoopback(r) {
			writeV1Error(w, http.StatusForbidden, "recording_delegation_disabled", "authenticated local OpenList delegation is disabled")
			return
		}
		request.Source = request.Source.Normalized()
		if !request.Target.Empty() || request.DeliveryTargetID == "" || request.URL != "" || request.Text != "" || len(request.MediaPaths) != 1 ||
			request.Source.Site != "showroom" || request.Source.Account == "" ||
			!tasks.ValidSourceSHA256(request.Source.ContentID) {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_payload", "OpenList delegation requires one recording, room, source SHA256 and target ID")
			return
		}
	}
	if request.RouteMode != routeModeShowroomOpenList && strings.TrimSpace(request.DeliveryTargetID) != "" {
		writeV1Error(w, http.StatusBadRequest, "invalid_delivery_target", "delivery_target_id is only valid for showroom_openlist")
		return
	}
	if request.RouteMode == routeModeExplicitTarget {
		if err := validateExplicitTarget(request.Target); err != nil {
			writeV1Error(w, http.StatusBadRequest, "invalid_explicit_target", err.Error())
			return
		}
	}

	task, managedByTGBot, err := s.taskFromV1Request(request, producerID, idempotencyKey)
	if err != nil {
		if errors.Is(err, errV1MediaPathNotAllowed) {
			writeV1Error(w, http.StatusForbidden, "media_path_not_allowed", "media path is not allowed")
			return
		}
		writeV1Error(w, http.StatusBadRequest, "invalid_task", err.Error())
		return
	}
	if request.RouteMode == routeModeShowroomBilibili {
		key := tasks.ShowroomBilibiliKey(task.Source.Normalized().Account, filepath.Base(task.MediaPaths[0]))
		if idempotencyKey != key {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_identity", "recording idempotency key does not match source")
			return
		}
		if s.planner == nil {
			writeV1Error(w, http.StatusServiceUnavailable, "route_planning_failed", "route planner unavailable")
			return
		}
		planned, planErr := s.planner.Plan(task)
		if planErr != nil {
			writeV1Error(w, http.StatusServiceUnavailable, "route_planning_failed", "route planner unavailable")
			return
		}
		var selected []tasks.Delivery
		for _, target := range planned.Deliveries {
			if target.Platform != tasks.PlatformBilibili || strings.TrimSpace(target.AccountID) == "" || target.Status != tasks.DeliveryPending {
				continue
			}
			// This producer delegates only Bilibili. The existing recorder
			// coordinator owns the other targets and their cleanup gate.
			target.Required = true
			target.DependsOn = nil
			if strings.TrimSpace(target.TitleTemplate) == "" {
				target.TitleTemplate = "【{person}】SHOWROOM " + strings.TrimSuffix(filepath.Base(task.MediaPaths[0]), filepath.Ext(task.MediaPaths[0]))
			}
			if strings.TrimSpace(target.SourceURL) == "" {
				target.SourceURL = "https://www.showroom-live.com/r/" + task.Source.Normalized().Account
			}
			selected = append(selected, target)
		}
		if len(selected) != 1 {
			writeV1Error(w, http.StatusUnprocessableEntity, "invalid_recording_route", "one enabled Bilibili account must be configured")
			return
		}
		task.Deliveries = selected
		task = task.FreezeDeliveries()
	} else if request.RouteMode == routeModeShowroomOpenList {
		key := tasks.ShowroomOpenListKey(task.Source.Normalized().Account, filepath.Base(task.MediaPaths[0]))
		if idempotencyKey != key {
			writeV1Error(w, http.StatusBadRequest, "invalid_recording_identity", "recording idempotency key does not match source")
			return
		}
		if s.planner == nil {
			writeV1Error(w, http.StatusServiceUnavailable, "route_planning_failed", "route planner unavailable")
			return
		}
		planned, planErr := s.planner.Plan(task)
		if planErr != nil {
			writeV1Error(w, http.StatusServiceUnavailable, "route_planning_failed", "route planner unavailable")
			return
		}
		var openLists []tasks.Delivery
		for _, target := range planned.Deliveries {
			if target.Platform == tasks.PlatformOpenList {
				openLists = append(openLists, target)
			}
		}
		if len(openLists) != 1 || openLists[0].TargetID != strings.TrimSpace(request.DeliveryTargetID) ||
			strings.TrimSpace(openLists[0].AccountID) == "" || openLists[0].Status != tasks.DeliveryPending || len(openLists[0].DependsOn) > 0 {
			writeV1Error(w, http.StatusUnprocessableEntity, "invalid_recording_route", "exactly one enabled pending OpenList target must match delivery_target_id and have no outstanding dependencies")
			return
		}
		selected := openLists[0]
		selected.Required = true
		task.Deliveries = []tasks.Delivery{selected}
		task = task.FreezeDeliveries()
	} else if request.RouteMode == routeModeExplicitTarget {
		// An explicit target is an intentional escape hatch for trusted producers:
		// freeze exactly this Telegram delivery and do not let route rules add or
		// replace destinations.
		task = task.FreezeDeliveries()
	} else if s.planner != nil {
		planned, planErr := s.planner.Plan(task)
		if planErr != nil {
			log.Printf("[API v1] route planning failed for producer %q: %v", producerID, planErr)
			writeV1Error(w, http.StatusInternalServerError, "route_planning_failed", "route planning failed")
			return
		}
		task = planned
	} else {
		task = task.FreezeDeliveries()
	}
	if len(task.Deliveries) == 0 {
		writeV1Error(w, http.StatusUnprocessableEntity, "no_delivery_target", "task has no delivery target after route planning")
		return
	}

	var record tasks.Record
	var existing bool
	if s.submitter != nil {
		record, existing, err = s.submitter.Submit(r.Context(), tasks.RecordForTask(task, "api-v1", managedByTGBot))
	} else {
		if s.queue == nil {
			writeV1Error(w, http.StatusServiceUnavailable, "queue_error", "task queue is unavailable")
			return
		}
		record, existing, err = s.ledger.CreateOrGetAndAccept(tasks.RecordForTask(task, "api-v1", managedByTGBot), s.queue.Push)
	}
	if err != nil {
		switch {
		case errors.Is(err, tasks.ErrIdempotencyConflict):
			writeV1Error(w, http.StatusConflict, "idempotency_conflict", err.Error())
		case errors.Is(err, tasks.ErrTaskAcceptance):
			log.Printf("[API v1] queue acceptance failed for producer %q: %v", producerID, err)
			writeV1Error(w, http.StatusServiceUnavailable, "queue_error", "task queue is unavailable")
		default:
			log.Printf("[API v1] durable submission failed for producer %q: %v", producerID, err)
			writeV1Error(w, http.StatusInternalServerError, "task_ledger_error", "task submission failed")
		}
		return
	}
	w.Header().Set("Idempotency-Key", idempotencyKey)
	w.Header().Set("Location", "/api/v1/tasks/"+record.ID)
	if existing {
		writeV1TaskResponse(w, http.StatusOK, record, true, true)
		return
	}
	writeV1TaskResponse(w, http.StatusAccepted, record, true, false)
}

func validateExplicitTarget(target tasks.Target) error {
	if target.Empty() {
		return errors.New("target is required for route_mode explicit_target")
	}
	// A username-only target is a valid Telegram peer reference. The Telegram
	// client resolves it through the configured account before delivery; keep
	// this form compatible with existing trusted producers such as Showroom.
	if strings.TrimSpace(target.Username) != "" {
		return nil
	}
	switch target.Kind {
	case tasks.PeerUser, tasks.PeerChat, tasks.PeerChannel, tasks.PeerSelf:
		return nil
	default:
		return fmt.Errorf("target kind %q is not a Telegram target", target.Kind)
	}
}

func (s *Server) taskFromV1Request(request createTaskRequest, producerID, idempotencyKey string) (tasks.Task, bool, error) {
	hasURL := strings.TrimSpace(request.URL) != ""
	hasMedia := len(request.MediaPaths) > 0
	hasText := strings.TrimSpace(request.Text) != ""
	if !hasURL && !hasMedia && !hasText {
		return tasks.Task{}, false, errors.New("url, media_paths, or text is required")
	}
	if hasURL && hasMedia {
		return tasks.Task{}, false, errors.New("url cannot be combined with media_paths")
	}

	task := tasks.Task{
		ID:          "api-v1-" + time.Now().Format("20060102-150405.000") + "-" + randomIDSuffix(),
		Target:      request.Target,
		URL:         strings.TrimSpace(request.URL),
		MediaPaths:  append([]string(nil), request.MediaPaths...),
		Text:        request.Text,
		Source:      request.Source,
		ProducerID:  producerID,
		ExternalKey: idempotencyKey,
		Status:      tasks.StatusPending,
		CreatedAt:   time.Now().UTC(),
	}
	task.UpdatedAt = task.CreatedAt
	if task.Target.Kind == tasks.PeerChannel {
		task.Target.ID = normalizeTargetID(task.Target.ID)
	}

	managedByTGBot := hasURL
	if hasURL {
		task.Kind = tasks.KindGet
		task.PayloadClass = tasks.PayloadURL
		task.SourceOwnership = tasks.SourceOwnedByTGBot
	} else {
		task.Kind = tasks.KindForward
		if hasMedia {
			canonicalPaths, err := s.checkForwardPaths(task.MediaPaths)
			if err != nil {
				return tasks.Task{}, false, fmt.Errorf("%w: %v", errV1MediaPathNotAllowed, err)
			}
			task.MediaPaths = canonicalPaths
			task.PayloadClass = tasks.PayloadMedia
		} else {
			task.PayloadClass = tasks.PayloadText
		}
		task.SourceOwnership = tasks.SourceOwnedExternal
	}
	if request.PayloadClass != "" && request.PayloadClass != task.PayloadClass {
		return tasks.Task{}, false, fmt.Errorf("payload_class %q does not match request payload %q", request.PayloadClass, task.PayloadClass)
	}
	if request.SourceOwnership != "" && request.SourceOwnership != task.SourceOwnership {
		return tasks.Task{}, false, fmt.Errorf("source_ownership %q does not match request payload %q", request.SourceOwnership, task.SourceOwnership)
	}
	return task, managedByTGBot, nil
}

func (s *Server) handleV1Task(w http.ResponseWriter, r *http.Request) {
	if s.ledger == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "task_ledger_unavailable", "task ledger is not configured")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
	if path == "" || strings.Contains(path, "//") {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(path, "/cancel") {
		id := strings.TrimSuffix(path, "/cancel")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeV1Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		s.cancelV1Task(w, r, id)
		return
	}
	if strings.HasSuffix(path, "/retry") {
		id := strings.TrimSuffix(path, "/retry")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeV1Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		s.retryV1Task(w, r, id)
		return
	}
	if strings.Contains(path, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeV1Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	record, found := s.ledger.Get(path)
	if !found {
		writeV1Error(w, http.StatusNotFound, "task_not_found", "task not found")
		return
	}
	writeV1TaskResponse(w, http.StatusOK, record, false, false)
}

// cancelV1Task stops a task the operator no longer wants.
//
// It refuses (409) when the ledger says the task already finished or has an
// upload in flight or of unknown outcome: canceling those would rewrite delivery
// history and could hide a duplicate that needs manual review.
func (s *Server) cancelV1Task(w http.ResponseWriter, r *http.Request, id string) {
	if s.canceler == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "cancel_unavailable", "cancel service is not configured")
		return
	}
	if _, found := s.ledger.Get(id); !found {
		writeV1Error(w, http.StatusNotFound, "task_not_found", "task not found")
		return
	}
	record, err := s.canceler.CancelTask(r.Context(), id)
	if err != nil {
		log.Printf("[API v1] cancel failed for task %q: %v", id, err)
		writeV1Error(w, http.StatusConflict, "task_not_cancelable", err.Error())
		return
	}
	writeV1TaskResponse(w, http.StatusOK, record, true, false)
}

func (s *Server) retryV1Task(w http.ResponseWriter, r *http.Request, id string) {
	record, found := s.ledger.Get(id)
	if !found {
		writeV1Error(w, http.StatusNotFound, "task_not_found", "task not found")
		return
	}
	if !record.Retryable(time.Now().UTC()) {
		writeV1Error(w, http.StatusConflict, "task_not_retryable", "task has no retained retryable payload or failed delivery")
		return
	}
	if s.retryer == nil {
		writeV1Error(w, http.StatusServiceUnavailable, "retry_unavailable", "retry service is not configured")
		return
	}
	updated, err := s.ledger.PrepareRetry(id, time.Now().UTC())
	if err != nil {
		log.Printf("[API v1] prepare retry failed for task %q: %v", id, err)
		writeV1Error(w, http.StatusInternalServerError, "task_ledger_error", "task ledger operation failed")
		return
	}
	if err := s.retryer.Retry(r.Context(), updated.Task); err != nil {
		log.Printf("[API v1] retry queue failed for task %q: %v", id, err)
		s.markFailed(id, "Retry queue error: "+err.Error())
		writeV1Error(w, http.StatusServiceUnavailable, "retry_queue_error", "retry queue is unavailable")
		return
	}
	writeV1TaskResponse(w, http.StatusAccepted, updated, true, false)
}

func publicTaskMessage(record tasks.Record, raw string) string {
	message := strings.TrimSpace(raw)
	if message == "" {
		return ""
	}
	paths := append([]string(nil), record.ArtifactPaths...)
	paths = append(paths, record.Task.MediaPaths...)
	for _, artifact := range record.Artifacts {
		paths = append(paths, artifact.Path)
	}
	replacements := make([]string, 0, len(paths)*3)
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		replacements = append(replacements, path, filepath.ToSlash(path), strings.ReplaceAll(path, "/", "\\"))
	}
	sort.SliceStable(replacements, func(i, j int) bool { return len(replacements[i]) > len(replacements[j]) })
	for _, path := range replacements {
		if path != "" {
			message = strings.ReplaceAll(message, path, "<artifact>")
		}
	}
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

func taskResponseForRecord(record tasks.Record, accepted, existing bool, now time.Time) taskResponse {
	deliveries := make([]taskDeliveryResponse, 0, len(record.Deliveries))
	for _, delivery := range record.Deliveries {
		deliveries = append(deliveries, taskDeliveryResponse{
			TargetID:                 delivery.TargetID,
			DisplayName:              delivery.DisplayName,
			Platform:                 delivery.Platform,
			AccountID:                delivery.AccountID,
			Required:                 delivery.Required,
			Status:                   delivery.Status,
			Attempts:                 delivery.Attempts,
			ExternalID:               delivery.ExternalID,
			ExternalURL:              delivery.ExternalURL,
			RemotePaths:              append([]string(nil), delivery.RemotePaths...),
			RemoteState:              delivery.RemoteState,
			ReceiptStrength:          delivery.OpenListReceiptStrength(),
			BilibiliPublicationState: delivery.BilibiliPublicationState(),
			ReceiptVerifiedAt:        delivery.ReceiptVerifiedAt,
			Error:                    publicTaskMessage(record, delivery.Error),
			UpdatedAt:                delivery.UpdatedAt,
		})
	}
	artifacts := make([]taskArtifactResponse, 0, len(record.Artifacts))
	for _, artifact := range record.Artifacts {
		artifacts = append(artifacts, taskArtifactResponse{
			ID: artifact.ID, Owner: artifact.Owner, State: artifact.State,
			SizeBytes: artifact.SizeBytes, SHA256: artifact.SHA256, Media: artifact.Media,
			RetainUntil: artifact.RetainUntil, DeletePolicy: artifact.DeletePolicy,
			UpdatedAt: artifact.UpdatedAt,
		})
	}
	return taskResponse{
		APIVersion:                   taskAPIVersion,
		TaskID:                       record.ID,
		Accepted:                     accepted,
		Existing:                     existing,
		Status:                       record.Status,
		Origin:                       record.Origin(),
		Terminal:                     record.Terminal(),
		RequiredDeliveriesComplete:   record.RequiredDeliveriesComplete(),
		RetryableDeliveriesRemaining: record.RetryableDeliveriesRemaining(now),
		Retryable:                    record.Retryable(now),
		FailedDeliveries:             record.FailedDeliveryCount(),
		UncertainDeliveries:          record.UncertainDeliveryCount(),
		PendingDeliveries:            record.PendingDeliveryCount(),
		ProducerID:                   record.Task.ProducerID,
		ExternalKey:                  record.Task.ExternalKey,
		PayloadClass:                 record.Task.PayloadClass,
		SourceOwnership:              record.EffectiveSourceOwnership(),
		SourceDisposition:            record.SourceDisposition(now),
		Error:                        publicTaskMessage(record, record.Error),
		Warning:                      publicTaskMessage(record, record.Warning),
		CreatedAt:                    record.CreatedAt,
		UpdatedAt:                    record.UpdatedAt,
		Queue: taskQueueResponse{
			Backend: record.Queue.Backend, State: record.Queue.State, Generation: record.Queue.Generation,
			LeaseUntil: record.Queue.LeaseUntil, DispatchAttempts: record.Queue.DispatchAttempts,
			NextDispatchAt: record.Queue.NextDispatchAt, ScheduledAt: record.Queue.ScheduledAt,
			EnqueuedAt: record.Queue.EnqueuedAt, StartedAt: record.Queue.StartedAt,
			FinishedAt: record.Queue.FinishedAt,
		},
		Deliveries: deliveries,
		Artifacts:  artifacts,
	}
}

func writeV1TaskResponse(w http.ResponseWriter, status int, record tasks.Record, accepted, existing bool) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(taskResponseForRecord(record, accepted, existing, time.Now().UTC()))
}

func writeV1Error(w http.ResponseWriter, status int, code, message string) {
	response := taskErrorResponse{APIVersion: taskAPIVersion}
	response.Error.Code = code
	response.Error.Message = message
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func decodeV1JSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain exactly one JSON object")
		}
		return fmt.Errorf("invalid trailing JSON: %w", err)
	}
	return nil
}

func validateProducerID(value string) error {
	if value == "" {
		return errors.New("producer_id is required")
	}
	if len(value) > 128 {
		return errors.New("producer_id must be at most 128 bytes")
	}
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_.:", r) {
			continue
		}
		return errors.New("producer_id may only contain letters, digits, '-', '_', '.', and ':'")
	}
	return nil
}

func validateIdempotencyKey(value string) error {
	if value == "" {
		return errors.New("Idempotency-Key header or external_key body field is required")
	}
	if len(value) > 255 {
		return errors.New("idempotency key must be at most 255 bytes")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("idempotency key must not contain control characters")
		}
	}
	return nil
}

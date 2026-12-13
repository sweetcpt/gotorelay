package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type recordingCreateRequest struct {
	RecordingID string              `json:"recording_id"`
	RoomKey     string              `json:"room_key"`
	RoomName    string              `json:"room_name"`
	GroupName   string              `json:"group_name"`
	FileName    string              `json:"file_name"`
	RecordedAt  time.Time           `json:"recorded_at"`
	Route       tasks.RouteSnapshot `json:"route"`
}

type deliveryClaimRequest struct {
	RecordingID  string `json:"recording_id"`
	DeliveryID   string `json:"delivery_id"`
	WorkerID     string `json:"worker_id"`
	LeaseSeconds int    `json:"lease_seconds"`
}

type deliveryHeartbeatRequest struct {
	RecordingID  string `json:"recording_id"`
	WorkerID     string `json:"worker_id"`
	LeaseSeconds int    `json:"lease_seconds"`
}

type deliveryCompleteRequest struct {
	RecordingID string               `json:"recording_id"`
	DeliveryID  string               `json:"delivery_id"`
	WorkerID    string               `json:"worker_id"`
	Outcome     tasks.DeliveryStatus `json:"outcome"`
	ExternalID  string               `json:"external_id"`
	ExternalURL string               `json:"external_url"`
	Error       string               `json:"error"`
}

func (s *Server) integrationGuard(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.integrationToken == "" {
			http.Error(w, "Showroom integration disabled", http.StatusServiceUnavailable)
			return
		}
		if !requestIsLoopback(r) {
			http.Error(w, "Loopback only", http.StatusForbidden)
			return
		}
		got := strings.TrimSpace(r.Header.Get("X-Integration-Token"))
		if got == "" {
			got = strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		}
		if got != s.integrationToken {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		handler(w, r)
	}
}

func requestIsLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handleRecordingCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || s.ledger == nil {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var request recordingCreateRequest
	if err := decodeIntegrationJSON(r, &request); err != nil {
		http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	record := tasks.NewRecordingRecord(tasks.RecordingInput{
		ID: request.RecordingID, RoomKey: request.RoomKey, RoomName: request.RoomName,
		GroupName: request.GroupName, FileName: request.FileName, RecordedAt: request.RecordedAt, Route: request.Route,
	})
	if len(request.Route.Deliveries) == 0 && s.p3Routes != nil {
		record = tasks.NewRecordingRecord(tasks.RecordingInput{
			ID: request.RecordingID, RoomKey: request.RoomKey, RoomName: request.RoomName,
			GroupName: request.GroupName, FileName: request.FileName, RecordedAt: request.RecordedAt,
			Route: s.p3Routes.RouteSnapshot(request.GroupName, request.RoomKey),
		})
	}
	if strings.TrimSpace(record.ID) == "" {
		http.Error(w, "recording_id is required", http.StatusBadRequest)
		return
	}
	created, existing, err := s.ledger.CreateOrGet(record)
	if err != nil {
		http.Error(w, "Task ledger error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	status := http.StatusCreated
	if existing {
		status = http.StatusOK
	}
	writeIntegrationRecord(w, status, created)
}

func (s *Server) handleRecordingSubresource(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/integrations/showroom/v1/recordings/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 || parts[1] != "events" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var event tasks.RecordingEvent
	if err := decodeIntegrationJSON(r, &event); err != nil {
		http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	updated, _, err := s.ledger.ApplyRecordingEvent(parts[0], event)
	if err != nil {
		writeIntegrationError(w, err)
		return
	}
	writeIntegrationRecord(w, http.StatusOK, updated)
}

func (s *Server) handleDeliveryClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || s.ledger == nil {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var request deliveryClaimRequest
	if err := decodeIntegrationJSON(r, &request); err != nil {
		http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if request.LeaseSeconds <= 0 || request.LeaseSeconds > 24*60*60 {
		request.LeaseSeconds = 15 * 60
	}
	record, delivery, err := s.ledger.ClaimRecordingDelivery(request.RecordingID, request.DeliveryID, request.WorkerID, time.Now().UTC(), time.Duration(request.LeaseSeconds)*time.Second)
	if err != nil {
		writeIntegrationErrorStatus(w, http.StatusConflict, err)
		return
	}
	writeJSONDelivery(w, http.StatusOK, record, delivery)
}

func (s *Server) handleDeliverySubresource(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/integrations/showroom/v1/deliveries/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	switch parts[1] {
	case "heartbeat":
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var request deliveryHeartbeatRequest
		if err := decodeIntegrationJSON(r, &request); err != nil {
			http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if request.LeaseSeconds <= 0 || request.LeaseSeconds > 24*60*60 {
			request.LeaseSeconds = 15 * 60
		}
		record, err := s.ledger.HeartbeatRecordingDelivery(request.RecordingID, parts[0], request.WorkerID, time.Now().UTC(), time.Duration(request.LeaseSeconds)*time.Second)
		if err != nil {
			writeIntegrationErrorStatus(w, http.StatusConflict, err)
			return
		}
		writeIntegrationRecord(w, http.StatusOK, record)
	case "complete":
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var request deliveryCompleteRequest
		if err := decodeIntegrationJSON(r, &request); err != nil {
			http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if request.DeliveryID == "" {
			request.DeliveryID = parts[0]
		}
		record, err := s.ledger.CompleteRecordingDelivery(request.RecordingID, request.DeliveryID, request.WorkerID, request.Outcome, request.ExternalID, request.ExternalURL, request.Error, time.Now().UTC())
		if err != nil {
			writeIntegrationErrorStatus(w, http.StatusConflict, err)
			return
		}
		writeIntegrationRecord(w, http.StatusOK, record)
	default:
		http.NotFound(w, r)
	}
}

func decodeIntegrationJSON(r *http.Request, value any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("multiple JSON values")
	}
	return nil
}

func writeIntegrationRecord(w http.ResponseWriter, status int, record tasks.Record) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(record)
}

func writeJSONDelivery(w http.ResponseWriter, status int, record tasks.Record, delivery tasks.Delivery) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Record   tasks.Record   `json:"record"`
		Delivery tasks.Delivery `json:"delivery"`
	}{record, delivery})
}

func writeIntegrationError(w http.ResponseWriter, err error) {
	writeIntegrationErrorStatus(w, http.StatusNotFound, err)
}

func writeIntegrationErrorStatus(w http.ResponseWriter, status int, err error) {
	http.Error(w, err.Error(), status)
}

package showroom

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gotobot/internal/collector"
)

// StateLister is the minimal view of the durable collector state the projector
// needs. *collectors.StateStore satisfies it.
type StateLister interface {
	List() ([]collectors.CollectorState, error)
}

// DashboardProjector turns the Go-native per-source Showroom collector state
// into the read-only dashboard file the operations/MCP layer already consumes.
// It is the Go replacement for the retired Python recorder's dashboard.json:
// the file's schema is identical, but it is now maintained by the single Go
// process instead of an external recorder. The interface is deliberately small
// so a future live-recorder scheduler can reuse it as a projection boundary.
type DashboardProjector struct {
	Path   string
	Names  map[string]string
	States StateLister
	Now    func() time.Time
}

// NewDashboardProjector builds a projector. names maps recorder room keys (e.g.
// JOY_KONOA_AMANO) to human display names.
func NewDashboardProjector(path string, names map[string]string, states StateLister) *DashboardProjector {
	return &DashboardProjector{
		Path:   strings.TrimSpace(path),
		Names:  names,
		States: states,
		Now:    time.Now,
	}
}

type dashboardRoom struct {
	DisplayName   string    `json:"display_name,omitempty"`
	State         string    `json:"state,omitempty"`
	Status        string    `json:"status,omitempty"`
	LastHeartbeat time.Time `json:"last_heartbeat,omitempty"`
	LastResult    string    `json:"last_result,omitempty"`
}

type dashboardToday struct {
	Date       string `json:"date"`
	Timezone   string `json:"timezone"`
	Coverage   string `json:"coverage"`
	Downloaded int    `json:"downloaded"`
	Failed     int    `json:"failed"`
}

type dashboardFile struct {
	SchemaVersion int                      `json:"schema_version"`
	UpdatedAt     time.Time                `json:"updated_at"`
	Date          string                   `json:"date"`
	Timezone      string                   `json:"timezone"`
	Coverage      string                   `json:"coverage"`
	Rooms         map[string]dashboardRoom `json:"rooms"`
	Today         dashboardToday           `json:"today"`
}

// Write projects the current collector state to the dashboard file atomically.
// It returns the number of rooms written. A non-Showroom-only or empty state
// leaves the file untouched so an unrelated collector never blanks the panel.
func (p *DashboardProjector) Write() (int, error) {
	if p == nil || p.Path == "" || p.States == nil {
		return 0, errors.New("showroom dashboard projector is not configured")
	}
	states, err := p.States.List()
	if err != nil {
		return 0, err
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	lowerNames := make(map[string]string, len(p.Names))
	for key, name := range p.Names {
		if k := strings.ToLower(strings.TrimSpace(key)); k != "" {
			lowerNames[k] = strings.TrimSpace(name)
		}
	}
	rooms := make(map[string]dashboardRoom)
	for _, state := range states {
		key := strings.TrimSpace(state.SourceKey)
		if !strings.HasPrefix(key, "showroom:") {
			continue
		}
		roomID := strings.TrimPrefix(key, "showroom:")
		if roomID == "" {
			continue
		}
		// Prefer the canonical recorder room key (case preserved) so the reader's
		// room-name map lookups stay valid; fall back to the raw source id.
		mapKey := roomID
		name := ""
		if n, ok := lowerNames[strings.ToLower(roomID)]; ok {
			name = n
			for canonical := range p.Names {
				if strings.EqualFold(strings.TrimSpace(canonical), roomID) {
					mapKey = strings.TrimSpace(canonical)
					break
				}
			}
		}
		room := dashboardRoom{DisplayName: name, LastHeartbeat: state.UpdatedAt}
		if state.UpdatedAt.IsZero() {
			room.LastHeartbeat = now().UTC()
		}
		switch {
		case strings.TrimSpace(state.LastError) != "":
			room.State = "failed"
			room.Status = "failed"
			room.LastResult = "failed"
		case cursorWasLive(state.Cursor):
			room.State = "recording"
			room.Status = "online"
		default:
			room.State = "idle"
			room.Status = "idle"
		}
		rooms[mapKey] = room
	}
	if len(rooms) == 0 {
		return 0, nil
	}
	ts := now().UTC()
	file := dashboardFile{
		SchemaVersion: 1,
		UpdatedAt:     ts,
		Date:          ts.Format("2006-01-02"),
		Timezone:      "Asia/Tokyo",
		Coverage:      "native",
		Rooms:         rooms,
		Today:         dashboardToday{Date: ts.Format("2006-01-02"), Timezone: "Asia/Tokyo", Coverage: "native"},
	}
	b, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := atomicWriteDashboard(p.Path, b); err != nil {
		return 0, err
	}
	return len(rooms), nil
}

// RunLoop projects immediately and then on every interval tick until stop is
// closed. It is safe to run as a single background goroutine.
func (p *DashboardProjector) RunLoop(interval time.Duration, stop <-chan struct{}) {
	if p == nil {
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}
	_, _ = p.Write()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			_, _ = p.Write()
		}
	}
}

func cursorWasLive(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	var cursor struct {
		WasLive *bool `json:"was_live"`
	}
	if err := json.Unmarshal([]byte(raw), &cursor); err != nil || cursor.WasLive == nil {
		return false
	}
	return *cursor.WasLive
}

func atomicWriteDashboard(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".dashboard-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// sortedRoomKeys is a small helper used by tests to keep deterministic output.
func sortedRoomKeys(m map[string]dashboardRoom) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

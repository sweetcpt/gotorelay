// showroom-browser-server serves a local-only 30-room dashboard fixture.
// It never contacts Showroom, Telegram, or a VPS.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"
)

type dashboardFixture struct {
	SchemaVersion int                    `json:"schema_version"`
	UpdatedAt     time.Time              `json:"updated_at"`
	Date          string                 `json:"date"`
	Timezone      string                 `json:"timezone"`
	Coverage      string                 `json:"coverage"`
	Downloads     int                    `json:"downloads"`
	Failures      int                    `json:"failures"`
	Rooms         map[string]roomFixture `json:"rooms"`
	RecentRecords []recordFixture        `json:"recent_records"`
}

type roomFixture struct {
	DisplayName   string            `json:"display_name"`
	Status        string            `json:"status"`
	LastHeartbeat time.Time         `json:"last_heartbeat"`
	LastResult    string            `json:"last_result"`
	Downloads     []downloadFixture `json:"downloads"`
	Events        []eventFixture    `json:"events"`
}

type downloadFixture struct {
	FinishedAt time.Time `json:"finished_at"`
	Result     string    `json:"result"`
}

type eventFixture struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
}

type recordFixture struct {
	Room   string    `json:"room"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

func main() {
	path, cleanup, err := dashboardFileFromArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	defer cleanup()

	now := time.Now().UTC()
	runtimeDir, err := os.MkdirTemp("", "showroom-browser-runtime-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(runtimeDir)
	events, err := ops.NewStore(filepath.Join(runtimeDir, "events.jsonl"), 100)
	if err != nil {
		log.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(runtimeDir, "ledger.json"))
	if err != nil {
		log.Fatal(err)
	}
	manager, err := ops.NewManager(filepath.Join(runtimeDir, "ops-targets.json"), filepath.Join(runtimeDir, "ops-routes.json"), filepath.Join(runtimeDir, "ops-audit.json"))
	if err != nil {
		log.Fatal(err)
	}
	p3Config, err := ops.NewP3ConfigStore(filepath.Join(runtimeDir, "p3-config.json"))
	if err != nil {
		log.Fatal(err)
	}
	accounts, err := ops.NewAccountStoreWithCredentials(filepath.Join(runtimeDir, "ops-accounts.json"), filepath.Join(runtimeDir, "credentials"))
	if err != nil {
		log.Fatal(err)
	}
	peoplePath := filepath.Join(runtimeDir, "people.yaml")
	if err := os.WriteFile(peoplePath, []byte("people: []\ntargets: []\n"), 0o600); err != nil {
		log.Fatal(err)
	}
	people, err := ops.NewSourcesTargetsStore(peoplePath)
	if err != nil {
		log.Fatal(err)
	}
	dashboard := ops.NewDashboard(events, "")
	dashboard.SetAdmin(manager, ledger, nil)
	dashboard.SetP3Config(p3Config)
	dashboard.SetShowroomReader(ops.NewShowroomReader(path, func() time.Time { return now }))
	dashboard.SetAccountStore(accounts)
	dashboard.SetSourcesTargetsStore(people)
	dashboard.SetSourceRegistry(ops.NewSourceRegistry(ops.RegistryOptions{}))
	port := os.Getenv("TGBOT_PREVIEW_PORT")
	if port == "" {
		port = "18766"
	}
	log.Printf("local media operations dashboard: http://127.0.0.1:%s/sources/showroom", port)
	log.Fatal(http.ListenAndServe("127.0.0.1:"+port, dashboardPreviewHandler(dashboard)))
}

func dashboardPreviewHandler(dashboard *ops.Dashboard) http.Handler {
	mux := http.NewServeMux()
	dashboard.Register(mux)
	return mux
}

// dashboardFileFromArgs returns an existing caller-owned dashboard file when
// -dashboard-file is provided, or creates the disposable 30-room demo file.
func dashboardFileFromArgs(args []string) (string, func(), error) {
	fs := flag.NewFlagSet("showroom-browser-server", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dashboardFile := fs.String("dashboard-file", "", "existing dashboard.json to serve")
	if err := fs.Parse(args); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(*dashboardFile) != "" {
		path := filepath.Clean(*dashboardFile)
		info, err := os.Stat(path)
		if err != nil {
			return "", nil, fmt.Errorf("dashboard file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", nil, fmt.Errorf("dashboard file is not regular: %s", path)
		}
		return path, func() {}, nil
	}
	path, cleanup, err := createDemoDashboard()
	if err != nil {
		return "", nil, err
	}
	return path, cleanup, nil
}

func createDemoDashboard() (string, func(), error) {
	dir, err := os.MkdirTemp("", "showroom-dashboard-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	now := time.Date(2026, 7, 19, 16, 0, 0, 0, time.UTC)
	fixture := dashboardFixture{
		SchemaVersion: 1,
		UpdatedAt:     now,
		Date:          "2026-07-19",
		Timezone:      "Asia/Tokyo",
		Coverage:      "fixture",
		Downloads:     12,
		Failures:      1,
		Rooms:         make(map[string]roomFixture, 30),
	}
	for i := 1; i <= 30; i++ {
		key := roomKey(i)
		status := "idle"
		lastResult := ""
		room := roomFixture{
			DisplayName:   "Showroom 房间 " + twoDigits(i),
			Status:        status,
			LastHeartbeat: now.Add(-time.Duration(i) * time.Minute),
			LastResult:    lastResult,
			Events:        []eventFixture{{At: now.Add(-time.Duration(i) * time.Minute), Kind: "heartbeat"}},
		}
		if i%5 == 0 {
			room.Status = "recording"
			room.Events = append(room.Events, eventFixture{At: now.Add(-2 * time.Minute), Kind: "recording_started"})
		}
		if i%3 == 0 {
			room.LastResult = "success"
			room.Downloads = []downloadFixture{{FinishedAt: now.Add(-time.Duration(i+1) * time.Minute), Result: "success"}}
			room.Events = append(room.Events, eventFixture{At: now.Add(-time.Duration(i+1) * time.Minute), Kind: "downloaded"})
		}
		fixture.Rooms[key] = room
	}
	fixture.RecentRecords = []recordFixture{{Room: "room-03", Status: "success", At: now.Add(-4 * time.Minute)}}

	path := filepath.Join(dir, "dashboard.json")
	b, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func roomKey(i int) string { return "room-" + twoDigits(i) }

func twoDigits(i int) string {
	if i < 10 {
		return "0" + string(rune('0'+i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}

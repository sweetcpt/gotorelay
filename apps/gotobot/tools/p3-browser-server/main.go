package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"

	"gotobot/internal/server/api"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func main() {
	dir, err := os.MkdirTemp("", "p3-browser-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	events, err := ops.NewStore(filepath.Join(dir, "events.jsonl"), 100)
	if err != nil {
		log.Fatal(err)
	}
	manager, err := ops.NewManager(filepath.Join(dir, "targets.json"), filepath.Join(dir, "routes.json"), filepath.Join(dir, "audit.json"))
	if err != nil {
		log.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		log.Fatal(err)
	}
	p3, err := ops.NewP3ConfigStore(filepath.Join(dir, "p3.json"))
	if err != nil {
		log.Fatal(err)
	}
	seed := tasks.NewRecordingRecord(tasks.RecordingInput{ID: "browser-recording", RoomKey: "room_demo_28", RoomName: "Demo"})
	if _, _, err := ledger.CreateOrGet(seed); err != nil {
		log.Fatal(err)
	}
	dashboard := ops.NewDashboard(events, "")
	dashboard.SetAdmin(manager, ledger, nil)
	dashboard.SetP3Config(p3)
	server := api.New(queue.New(1), nil, nil, ledger, "", dashboard)
	log.Println("P3 browser smoke server listening on http://127.0.0.1:18765")
	log.Fatal(http.ListenAndServe("127.0.0.1:18765", server.Handler()))
}

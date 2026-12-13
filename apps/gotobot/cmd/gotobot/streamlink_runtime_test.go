package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
)

func TestNativeStreamlinkOwnerAndReceipts(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{StateDir: filepath.Join(root, "state"), TempDir: filepath.Join(root, "temp"), StreamlinkPath: "streamlink", StreamlinkConfigFile: filepath.Join(root, "sources.json"), StreamlinkRecordingOwner: "go", QueueCapacity: 4, QueueConcurrency: 1}
	db, err := openRuntimeStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, dispatcher, _, err := newTaskRuntime(cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := ops.NewStreamlinkTargetStore(cfg.StreamlinkConfigFile, "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := targets.Upsert(ops.StreamlinkTarget{ID: "example", DisplayName: "Fixture", URL: "https://example.org/live", Enabled: true, RecordOnce: true})
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*streamlinkRuntime, error) {
		return openStreamlinkRuntime(cfg, targets, db, ledger, recordingSink{fixtureRecordingPlan(true), dispatcher})
	}
	state := filepath.Join(root, "state.json")
	write := func(s string) {
		if err := os.WriteFile(state, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{"{", `{"targets":{},"pending_deliveries":{"example":{}}}`, `{"targets":{"example":{"pid":123}}}`, `{"targets":{},"pending_deliveries":null}`} {
		write(invalid)
		if r, err := open(); err == nil {
			r.lock.Close()
			t.Fatal("legacy owner or invalid journal accepted")
		}
	}
	write(`{"targets":{"example":{"completed_revision":"` + target.UpdatedAt.Format(time.RFC3339Nano) + `"}}}`)
	r, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.lock.Close()
	if other, err := open(); err == nil {
		other.lock.Close()
		t.Fatal("dual owner")
	}
	check := func(want string) {
		r.poll(t.Context())
		t.Helper()
		view, err := targets.Read()
		if err != nil || view.Status.Targets[target.ID].State != want {
			t.Fatalf("want %s got %+v err=%v", want, view.Status, err)
		}
	}
	check("completed_once")
	target.Quality = "720p"
	if _, err := targets.Upsert(target); err != nil {
		t.Fatal(err)
	}
	r.recorder.ProbeDisk = func(string) (int64, error) { return 10 << 30, nil }
	r.recorder.Runner = func(ctx context.Context, opts processrun.Options, name string, args ...string) (processrun.Result, error) {
		if args[len(args)-1] != "720p" {
			t.Error("lost updated quality")
		}
		return processrun.Result{}, os.WriteFile(args[1], []byte("capture"), 0600)
	}
	check("recording")
	select {
	case id := <-r.done:
		r.active[id]()
		delete(r.active, id)
	case <-time.After(5 * time.Second):
		t.Fatal("capture did not finish")
	}
	check("waiting_delivery")
	rows := ledger.Records()
	if len(rows) != 1 || rows[0].Artifacts[0].DeletePolicy != tasks.DeleteNever {
		t.Fatal("missing durable retained recording")
	}
	if _, err := ledger.Update(rows[0].ID, func(rec *tasks.Record) { rec.Deliveries[0].Status = tasks.DeliveryUncertain }); err != nil {
		t.Fatal(err)
	}
	check("waiting_delivery")
	r.lock.Close()
	r, err = open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.lock.Close()
	check("waiting_delivery")
	if _, err := ledger.Update(rows[0].ID, func(rec *tasks.Record) {
		rec.Deliveries[0].Status = tasks.DeliverySuccess
		rec.Deliveries[0].Attempts = 1
		rec.Deliveries[0].UpdatedAt = time.Now().UTC()
		rec.Deliveries[0].ExternalID = "message-42"
	}); err != nil {
		t.Fatal(err)
	}
	check("completed_once")
}

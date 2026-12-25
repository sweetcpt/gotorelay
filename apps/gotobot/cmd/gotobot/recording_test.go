package main

import (
	"context"
	"errors"
	"gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type fixtureRecordingPlan bool

func (p fixtureRecordingPlan) Plan(task tasks.Task) (tasks.Task, error) {
	if p {
		task.Deliveries = []tasks.Delivery{{TargetID: "telegram:fixture", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending}}
		if task.Source.Site == "showroom" {
			task.Deliveries = []tasks.Delivery{
				{TargetID: "bilibili:fixture", Platform: tasks.PlatformBilibili, Status: tasks.DeliveryPending},
				{TargetID: "openlist:fixture", Platform: tasks.PlatformOpenList, Status: tasks.DeliveryPending},
			}
		}
	}
	return task, nil
}
func TestRecordingRestartWithoutRecapture(t *testing.T) {
	for _, tc := range []struct {
		name, site string
		allow      bool
		policy     tasks.DeletePolicy
	}{
		{"showroom", "showroom", false, tasks.DeleteAfterRetention},
		{"retain", "streamlink", false, tasks.DeleteNever},
		{"cleanup", "streamlink", true, tasks.DeleteAfterRetention},
	} {
		t.Run(tc.name, func(t *testing.T) { testRecordingRestart(t, tc.site, tc.allow, tc.policy) })
	}
}
func testRecordingRestart(t *testing.T, site string, allow bool, policy tasks.DeletePolicy) {
	root := t.TempDir()
	cfg := config.Config{StateDir: filepath.Join(root, "state"), TempDir: filepath.Join(root, "temp"), StreamlinkPath: "streamlink", ShowroomRecordingOwner: "go", QueueCapacity: 2, QueueConcurrency: 1}
	req := media.StreamlinkRequest{Site: site, Options: media.CaptureOptions{DeleteAfterDelivery: allow}, Account: "room", ContentID: "session", URL: "https://example.org/live"}
	calls := 0
	for attempt, want := range []string{media.RecordingReady, media.RecordingSubmitted, media.RecordingSubmitted} {
		db, err := openRuntimeStore(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ledger, dispatcher, _, err := newTaskRuntime(cfg, db)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := configuredRecorder(cfg, db, fixtureRecordingPlan(attempt != 0), dispatcher)
		if err != nil {
			t.Fatal(err)
		}
		r := rec.(media.StreamlinkRecorder)
		r.ProbeDisk = func(string) (int64, error) { return 10 << 30, nil }
		r.Runner = func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			calls++
			return processrun.Result{}, os.WriteFile(args[1], []byte("recording"), 0600)
		}
		var result media.CompletedRecording
		if attempt == 1 {
			if err := recoverReadyRecordings(t.Context(), db, r, config.Config{StreamlinkRecordingOwner: "go", ShowroomRecordingOwner: "go"}); err != nil {
				t.Fatal(err)
			}
			entry, found, err := db.GetRecording(t.Context(), req)
			if err != nil || !found {
				t.Fatalf("staged recording lost during startup: found=%v err=%v", found, err)
			}
			result = entry.Recording
		} else {
			result, err = r.Record(t.Context(), req)
		}
		if (err != nil) != (attempt == 0) {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		e, ok, err := db.GetRecording(t.Context(), req)
		if err != nil || !ok || e.State != want || e.Recording != result {
			t.Fatalf("attempt %d: %+v %v", attempt, e, err)
		}
		rows := ledger.Records()
		if attempt == 0 {
			if len(rows) != 0 {
				t.Fatal("task without destinations")
			}
			bad := result
			if site == "streamlink" {
				bad.DeleteAfterDelivery = !allow
				if err := (recordingSink{fixtureRecordingPlan(true), dispatcher}).AcceptRecording(t.Context(), bad); err == nil || len(ledger.Records()) != 0 {
					t.Fatal("policy change did not roll back")
				}
				bad = result
			}
			bad.Size++
			if err := (recordingSink{fixtureRecordingPlan(true), dispatcher}).AcceptRecording(t.Context(), bad); err == nil || len(ledger.Records()) != 0 {
				t.Fatal("mismatch did not roll back")
			}
		} else if len(rows) != 1 || len(rows[0].Artifacts) != 1 || rows[0].Artifacts[0].DeletePolicy != policy || rows[0].Artifacts[0].SHA256 != result.SHA256 || rows[0].Queue.State != tasks.QueuePending {
			t.Fatal("durable submission missing")
		} else if site == "showroom" {
			ds := rows[0].Deliveries
			if len(ds) != 2 || !ds[0].Required || !ds[1].Required {
				t.Fatal("Showroom upload receipt requirements lost")
			}
		} else if len(rows[0].Deliveries) != 1 {
			t.Fatal("streamlink destination missing")
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("capture count %d", calls)
	}
	// A read-only Showroom room-config file is allowed alongside native ownership.
	cfg.ShowroomConfigFile = "legacy"
	if _, err := configuredRecorder(cfg, nil, nil, nil); err != nil {
		t.Fatalf("read-only showroom config must not block native recording: %v", err)
	}
	// An external Streamlink owner is a real dual-owner conflict and must fail.
	cfg.ShowroomConfigFile = ""
	cfg.StreamlinkConfigFile = "legacy"
	cfg.StreamlinkRecordingOwner = ""
	if _, err := configuredRecorder(cfg, nil, nil, nil); err == nil {
		t.Fatal("dual streamlink owners admitted")
	}
}

func TestSQLiteRecordingReservationExcludesOtherSessionsForSameAccount(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "runtime.db")
	db, err := store.OpenRuntime(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	first := media.CompletedRecording{Site: "showroom", Account: "room", ContentID: "live-one", Path: filepath.Join(root, "first.ts")}
	second := media.CompletedRecording{Site: "showroom", Account: "room", ContentID: "live-two", Path: filepath.Join(root, "second.ts")}
	reserve := func(r media.CompletedRecording, want bool) {
		t.Helper()
		if got, err := db.ReserveRecording(t.Context(), r); got != want || err != nil {
			t.Fatalf("reserve %s = %v, %v; want %v", r.ContentID, got, err, want)
		}
	}
	reserve(first, true)
	reserve(second, false)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.OpenRuntime(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reserve(second, false)
	if err := db.InterruptRecording(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	reserve(second, true)
	reserve(first, false)
}

func TestRecordingRealRemuxRecovery(t *testing.T) {
	exe, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	root := t.TempDir()
	cfg := config.Config{StateDir: filepath.Join(root, "state"), TempDir: filepath.Join(root, "temp"), StreamlinkPath: "streamlink", ShowroomRecordingOwner: "go", QueueCapacity: 2, QueueConcurrency: 1}
	req := media.StreamlinkRequest{Site: "streamlink", Account: "fixture", ContentID: "one", URL: "https://example.org/live", Options: media.CaptureOptions{RemuxToMP4: true, FFmpegPath: exe}}
	for attempt := 0; attempt < 2; attempt++ {
		db, err := openRuntimeStore(cfg)
		if err != nil {
			t.Fatal(err)
		}
		ledger, dispatcher, _, err := newTaskRuntime(cfg, db)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := configuredRecorder(cfg, db, fixtureRecordingPlan(attempt == 1), dispatcher)
		if err != nil {
			t.Fatal(err)
		}
		r := rec.(media.StreamlinkRecorder)
		r.ProbeDisk = func(string) (int64, error) { return 10 << 30, nil }
		r.Runner = func(ctx context.Context, opts processrun.Options, name string, args ...string) (processrun.Result, error) {
			if attempt != 0 {
				t.Fatal("restarted capture or remux")
			}
			if name == "streamlink" {
				return processrun.RunWithOptions(ctx, opts, exe, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "color=size=160x90:rate=10", "-t", "1", "-c:v", "mpeg2video", "-f", "mpegts", args[1])
			}
			if name != exe || opts.ResourceWeight != 60 {
				t.Fatal("unexpected remux process")
			}
			return processrun.RunWithOptions(ctx, opts, name, args...)
		}
		result, err := r.Record(t.Context(), req)
		if (err != nil) != (attempt == 0) || result.OriginalSize <= 0 || result.Size <= 0 || result.OriginalSHA256 == result.SHA256 || filepath.Ext(result.Path) != ".mp4" {
			t.Fatalf("attempt=%d result=%+v err=%v", attempt, result, err)
		}
		if attempt == 1 {
			rows := ledger.Records()
			if len(rows) != 1 || len(rows[0].Artifacts) != 2 || len(rows[0].Task.MediaPaths) != 1 || rows[0].Task.MediaPaths[0] != result.Path {
				t.Fatal("expected one delivery file and two managed artifacts")
			}
			for _, a := range rows[0].Artifacts {
				if a.DeletePolicy != tasks.DeleteNever {
					t.Fatal("remux lost retention policy")
				}
			}
			if err := os.WriteFile(result.OriginalPath, []byte("modified"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := r.ResumeRecording(t.Context(), result); !errors.Is(err, media.ErrInvalidMedia) {
				t.Fatal("changed original accepted")
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

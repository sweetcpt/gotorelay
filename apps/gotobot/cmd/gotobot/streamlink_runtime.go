package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
	"gotobot/internal/store"
)

type streamlinkRuntime struct {
	targets   *ops.StreamlinkTargetStore
	recorder  media.StreamlinkRecorder
	db        *store.Store
	ledger    *tasks.Ledger
	lock      *os.File
	completed map[string]string
	ffmpeg    string
	active    map[string]context.CancelFunc
	done      chan string
}

func openStreamlinkRuntime(cfg config.Config, targets *ops.StreamlinkTargetStore, db *store.Store, ledger *tasks.Ledger, sink recordingSink) (*streamlinkRuntime, error) {
	switch cfg.StreamlinkRecordingOwner {
	case "", "external":
		return nil, nil
	case "go":
	default:
		return nil, errors.New("invalid streamlink_recording_owner")
	}
	if targets == nil || !filepath.IsAbs(cfg.TempDir) || cfg.StreamlinkPath == "" || db == nil || ledger == nil {
		return nil, errors.New("native streamlink requires configuration, SQLite, managed output and executable")
	}
	lock, err := store.LockStreamlinkConfig(cfg.StreamlinkConfigFile)
	if err != nil {
		return nil, err
	}
	snapshot, err := targets.NativeSnapshot()
	if err != nil {
		lock.Close()
		return nil, err
	}
	completed, err := targets.CheckLegacyJournal(snapshot)
	if err != nil {
		lock.Close()
		return nil, err
	}
	rec := media.StreamlinkRecorder{Executable: cfg.StreamlinkPath, DataDir: filepath.Dir(cfg.TempDir), OutputDir: cfg.TempDir, Timeout: 24 * time.Hour, Journal: db, Sink: sink}
	return &streamlinkRuntime{targets: targets, recorder: rec, db: db, ledger: ledger, lock: lock, completed: completed, ffmpeg: cfg.FFmpegPath, active: map[string]context.CancelFunc{}, done: make(chan string, 32)}, nil
}

func (r *streamlinkRuntime) run(ctx context.Context) {
	defer r.lock.Close()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, cancel := range r.active {
				cancel()
			}
			for len(r.active) > 0 {
				delete(r.active, <-r.done)
			}
			return
		case id := <-r.done:
			r.active[id]()
			delete(r.active, id)
		case <-timer.C:
			timer.Reset(r.poll(ctx))
		}
	}
}

func (r *streamlinkRuntime) poll(ctx context.Context) time.Duration {
	cfg, err := r.targets.NativeSnapshot()
	if err != nil {
		log.Print("native streamlink configuration unavailable; new starts paused")
		return 15 * time.Second
	}
	interval := time.Duration(cfg.PollIntervalSeconds) * time.Second
	for id, cancel := range r.active {
		if !cfg.Enabled || !cfg.Targets[id].Enabled {
			cancel()
		}
	}
	ids := make([]string, 0, len(cfg.Targets))
	for id := range cfg.Targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	status := ops.StreamlinkStatus{Version: 2, UpdatedAt: time.Now().UTC(), Targets: map[string]ops.StreamlinkTargetStatus{}}
	for _, id := range ids {
		t := cfg.Targets[id]
		row := ops.StreamlinkTargetStatus{TargetID: id, LastCheckedAt: status.UpdatedAt, State: "disabled"}
		switch {
		case r.active[id] != nil:
			row.State = "recording"
		case cfg.Enabled && t.Enabled:
			row.State = r.schedule(ctx, cfg, t)
		}
		status.Targets[id] = row
	}
	r.targets.SetNativeStatus(status)
	return interval
}

func (r *streamlinkRuntime) schedule(ctx context.Context, cfg ops.StreamlinkConfig, t ops.StreamlinkTarget) string {
	prev, state, task, err := r.db.LatestStreamlink(ctx, t.ID)
	if err != nil {
		return "journal_unavailable"
	}
	rev := t.UpdatedAt.UTC().Format(time.RFC3339Nano)
	if state != "" {
		if state != media.RecordingSubmitted {
			return state
		}
		record, ok := r.ledger.Get(task)
		if !ok || len(record.Deliveries) == 0 || record.SuccessfulDeliveryCount() != len(record.Deliveries) {
			return "waiting_delivery"
		}
		if t.RecordOnce && strings.HasSuffix(prev, "_"+rev) {
			return "completed_once"
		}
	}
	if t.RecordOnce && r.completed[t.ID] == rev {
		return "completed_once"
	}
	if len(r.active) >= cfg.MaxConcurrent || ctx.Err() != nil {
		return "waiting_capacity"
	}
	content := fmt.Sprintf("%020d_%s", time.Now().UTC().UnixNano(), rev)
	if content <= prev {
		return "clock_review"
	}
	req := media.StreamlinkRequest{Site: "streamlink", Account: t.ID, ContentID: content, URL: t.URL, Options: media.CaptureOptions{Quality: t.Quality, RetryStreamsSeconds: t.RetryStreamsSeconds, RetryOpenAttempts: t.RetryOpenAttempts, AuthProfile: t.AuthProfile, ProfileDir: cfg.ProfileDir, NiconicoTimeshiftOffset: t.NiconicoTimeshiftOffset, RemuxToMP4: t.RemuxToMP4, FFmpegPath: r.ffmpeg, DeleteAfterDelivery: t.DeleteAfterDelivery}}
	child, cancel := context.WithCancel(ctx)
	r.active[t.ID] = cancel
	go func() {
		defer func() { r.done <- t.ID }()
		if _, err := r.recorder.Record(child, req); err != nil && child.Err() == nil {
			log.Print("native Streamlink capture or submission failed; inspect recording journal")
		}
	}()
	return "recording"
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"gotobot/internal/collector"
	"gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
	"log"
	"path/filepath"
	"time"
)

type recordingSink struct {
	planner   tasks.Planner
	submitter collectors.RecordSubmitter
}

func configuredRecorder(cfg config.Config, db *store.Store, planner tasks.Planner, submitter collectors.RecordSubmitter) (media.Recorder, error) {
	switch cfg.ShowroomRecordingOwner {
	case "", "external":
		return nil, nil
	case "go":
	default:
		return nil, errors.New("showroom_recording_owner must be external or go")
	}
	// A Showroom config file is the read-only room/delivery catalogue (also used
	// by the configured-rooms MCP view); it does NOT imply an external recording
	// owner. Only an external Streamlink owner still conflicts with native
	// recording. This lets showroom_recording_owner=go coexist with the room list.
	if cfg.StreamlinkConfigFile != "" && cfg.StreamlinkRecordingOwner != "go" {
		return nil, errors.New("legacy recorder configuration present: stop and retire external owners before native recording")
	}
	if !filepath.IsAbs(cfg.TempDir) || cfg.StreamlinkPath == "" {
		return nil, errors.New("native recorder requires absolute temp_dir and streamlink_path")
	}
	return media.StreamlinkRecorder{Executable: cfg.StreamlinkPath, DataDir: filepath.Dir(cfg.TempDir), OutputDir: cfg.TempDir, Timeout: 24 * time.Hour, Journal: db, Sink: recordingSink{planner, submitter}}, nil
}

func (s recordingSink) AcceptRecording(ctx context.Context, r media.CompletedRecording) error {
	key, err := json.Marshal([]string{r.Site, r.Account, r.ContentID})
	if err != nil {
		return err
	}
	id := fmt.Sprintf("recording-%x", sha256.Sum256(key))
	task, err := s.planner.Plan(tasks.Task{ID: id, Kind: tasks.KindForward, ProducerID: "native-recording", ExternalKey: id, PayloadClass: tasks.PayloadMedia, SourceOwnership: tasks.SourceOwnedByTGBot, MediaPaths: []string{r.Path}, Source: tasks.RouteSource{Site: r.Site, Account: r.Account, ContentID: r.ContentID}})
	if err != nil {
		return err
	}
	if len(task.Deliveries) == 0 {
		return errors.New("no configured recording destinations")
	}
	// Every selected Showroom upload must have a receipt before this
	// recorder can release its only local copy.
	if r.Site == "showroom" {
		for i := range task.Deliveries {
			task.Deliveries[i].Required = true
		}
	}
	record := tasks.RecordForTask(task, "native-recording", true)
	now := time.Now().UTC()
	record.ArtifactPaths = []string{r.Path}
	policy := tasks.DeleteAfterRetention
	if r.Site == "streamlink" && !r.DeleteAfterDelivery {
		policy = tasks.DeleteNever
	}
	record.Artifacts = []tasks.ArtifactRef{{ID: id, Path: r.Path, SizeBytes: r.Size, SHA256: r.SHA256, Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactReady, DeletePolicy: policy, CreatedAt: now, UpdatedAt: now}}
	if r.OriginalPath != "" {
		source := record.Artifacts[0]
		source.ID += "-original"
		source.Path, source.SizeBytes, source.SHA256 = r.OriginalPath, r.OriginalSize, r.OriginalSHA256
		record.Artifacts = append(record.Artifacts, source)
		record.ArtifactPaths = append(record.ArtifactPaths, source.Path)
	}
	_, _, err = s.submitter.Submit(ctx, record)
	return err
}

func recoverReadyRecordings(ctx context.Context, db *store.Store, recorder media.StreamlinkRecorder, cfg config.Config) error {
	return db.WalkReadyRecordings(ctx, func(r media.CompletedRecording) {
		if !(r.Site == "showroom" && cfg.ShowroomRecordingOwner == "go" || r.Site == "streamlink" && cfg.StreamlinkRecordingOwner == "go") {
			return
		}
		if err := recorder.ResumeRecording(ctx, r); err != nil && ctx.Err() == nil {
			log.Printf("staged recording remains pending: %s", recordingRecoveryError(err))
		}
	})
}

func recordingRecoveryError(err error) string {
	if errors.Is(err, media.ErrInvalidMedia) {
		return "artifact fingerprint mismatch"
	}
	return "artifact verification or task submission failed"
}

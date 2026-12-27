package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	"path/filepath"
)

var _ media.RecordingJournal = (*Store)(nil)
var errRecordingConflict = errors.New("recording session state or artifact mismatch")

func (s *Store) GetRecording(ctx context.Context, q media.StreamlinkRequest) (media.RecordingJournalEntry, bool, error) {
	e := media.RecordingJournalEntry{Recording: media.CompletedRecording{Site: q.Site, Account: q.Account, ContentID: q.ContentID}}
	err := s.read.QueryRowContext(ctx, `SELECT file_path,file_size,sha256,original_path,original_size,original_sha256,delete_after_delivery,state FROM recording_sessions WHERE site=? AND account=? AND content_id=?`, q.Site, q.Account, q.ContentID).Scan(&e.Recording.Path, &e.Recording.Size, &e.Recording.SHA256, &e.Recording.OriginalPath, &e.Recording.OriginalSize, &e.Recording.OriginalSHA256, &e.Recording.DeleteAfterDelivery, &e.State)
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	return e, err == nil, err
}

// WalkReadyRecordings pages staged files without holding a database reader
// while a visitor verifies media and submits its task.
func (s *Store) WalkReadyRecordings(ctx context.Context, visit func(media.CompletedRecording)) error {
	const pageSize = 64
	var after media.CompletedRecording
	for {
		rows, err := s.read.QueryContext(ctx, `SELECT site,account,content_id,file_path,file_size,sha256,original_path,original_size,original_sha256,delete_after_delivery
 FROM recording_sessions WHERE state='ready' AND (site,account,content_id)>(?,?,?)
 ORDER BY site,account,content_id LIMIT ?`, after.Site, after.Account, after.ContentID, pageSize)
		if err != nil {
			return err
		}
		page := make([]media.CompletedRecording, 0, pageSize)
		for rows.Next() {
			var r media.CompletedRecording
			if err := rows.Scan(&r.Site, &r.Account, &r.ContentID, &r.Path, &r.Size, &r.SHA256, &r.OriginalPath, &r.OriginalSize, &r.OriginalSHA256, &r.DeleteAfterDelivery); err != nil {
				rows.Close()
				return err
			}
			page = append(page, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range page {
			if err := ctx.Err(); err != nil {
				return err
			}
			visit(r)
		}
		if len(page) < pageSize {
			return ctx.Err()
		}
		after = page[len(page)-1]
	}
}

func (s *Store) ReserveRecording(ctx context.Context, r media.CompletedRecording) (bool, error) {
	if r.Site == "" || r.Account == "" || r.ContentID == "" || !filepath.IsAbs(r.Path) {
		return false, errRecordingConflict
	}
	res, err := s.write.ExecContext(ctx, `INSERT INTO recording_sessions(site,account,content_id,file_path,delete_after_delivery,state) SELECT ?,?,?,?,?, 'capturing'
        WHERE NOT EXISTS (
            SELECT 1 FROM recording_sessions WHERE site=? AND account=? AND state='capturing'
        )
        ON CONFLICT(site,account,content_id) DO NOTHING`, r.Site, r.Account, r.ContentID, r.Path, r.DeleteAfterDelivery, r.Site, r.Account)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) StageRecording(ctx context.Context, r media.CompletedRecording) error {
	digest, err := hex.DecodeString(r.SHA256)
	if err != nil || len(digest) != 32 || r.Size <= 0 {
		return errRecordingConflict
	}
	reserved := capturePath(r)
	if r.OriginalPath != "" {
		digest, err := hex.DecodeString(r.OriginalSHA256)
		stem := "recording"
		if r.Site == "showroom" {
			if at, ok := media.ShowroomRecordingTime(reserved); ok {
				stem = media.ShowroomRecordingStem(r.Account, at)
			}
		}
		if err != nil || len(digest) != 32 || r.OriginalSize <= 0 || r.Path != filepath.Join(filepath.Dir(reserved), stem+".mp4") || filepath.Base(reserved) != stem+".ts" {
			return errRecordingConflict
		}
	}
	res, err := s.write.ExecContext(ctx, `UPDATE recording_sessions SET file_path=?,original_path=?,original_size=?,original_sha256=?,file_size=?,sha256=?,state='ready'  WHERE site=? AND account=? AND content_id=? AND file_path=? AND state='capturing'`, r.Path, r.OriginalPath, r.OriginalSize, r.OriginalSHA256, r.Size, r.SHA256, r.Site, r.Account, r.ContentID, reserved)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errRecordingConflict
	}
	return nil
}

func capturePath(r media.CompletedRecording) string {
	if r.OriginalPath != "" {
		return r.OriginalPath
	}
	return r.Path
}

func (s *Store) InterruptRecording(ctx context.Context, r media.CompletedRecording) error {
	_, err := s.write.ExecContext(ctx, `UPDATE recording_sessions SET state='interrupted',file_size=? WHERE site=? AND account=? AND content_id=? AND file_path=? AND state='capturing'`, r.Size, r.Site, r.Account, r.ContentID, capturePath(r))
	return err
}

// The task transaction already committed the state change. Confirm its exact
// artifact without treating an arbitrary sink's return as durable evidence.
func (s *Store) MarkRecordingSubmitted(ctx context.Context, r media.CompletedRecording) error {
	e, ok, err := s.GetRecording(ctx, media.StreamlinkRequest{Site: r.Site, Account: r.Account, ContentID: r.ContentID})
	if err != nil {
		return err
	}
	if !ok || e.State != media.RecordingSubmitted || e.Recording != r {
		return errRecordingConflict
	}
	return nil
}

func bindRecording(ctx context.Context, tx *sql.Tx, r tasks.Record) error {
	if r.Entry != "native-recording" {
		return nil
	}
	if len(r.Artifacts) < 1 || len(r.Artifacts) > 2 || len(r.Deliveries) == 0 {
		return errRecordingConflict
	}
	a := r.Artifacts[0]
	src := r.Task.Source
	if len(r.Task.MediaPaths) != 1 {
		return errRecordingConflict
	}
	var original tasks.ArtifactRef
	if len(r.Artifacts) == 2 {
		original = r.Artifacts[1]
		if a.Path != r.Task.MediaPaths[0] {
			a, original = original, a
		}
		if original.Path == "" || original.DeletePolicy != a.DeletePolicy || original.Owner != a.Owner {
			return errRecordingConflict
		}
	}
	if a.Path != r.Task.MediaPaths[0] {
		return errRecordingConflict
	}
	res, err := tx.ExecContext(ctx, `UPDATE recording_sessions SET state='submitted',task_id=? WHERE site=? AND account=? AND content_id=? AND file_path=? AND file_size=? AND sha256=? AND original_path=? AND original_size=? AND original_sha256=? AND (site!='streamlink' OR delete_after_delivery=?) AND state='ready'`, r.ID, src.Site, src.Account, src.ContentID, a.Path, a.SizeBytes, a.SHA256, original.Path, original.SizeBytes, original.SHA256, a.DeletePolicy == tasks.DeleteAfterRetention)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errRecordingConflict
	}
	return nil
}

// LatestStreamlink uses the recording primary key and sortable capture IDs.
func (s *Store) LatestStreamlink(ctx context.Context, account string) (id, state, task string, err error) {
	err = s.read.QueryRowContext(ctx, `SELECT content_id,state,task_id FROM recording_sessions WHERE site='streamlink' AND account=? ORDER BY content_id DESC LIMIT 1`, account).Scan(&id, &state, &task)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/delivery/receipts"
)

type Receipt struct {
	Platform, ExternalID, ExternalURL, RemoteState string
	VerifiedAt                                     int64
	ReconciledBy                                   string
}

var acfunID = regexp.MustCompile(`^AC[0-9]+$`)

// invalidReceiptSQL uses alias d and mirrors validate, including for rows
// imported from legacy databases rather than created through RecordSuccess.
const invalidReceiptSQL = `(d.status<>'succeeded' OR d.receipt_at<=0
 OR d.target_type NOT IN ('telegram','bilibili','acfun','openlist','qq')
 OR (d.target_type IN ('bilibili','acfun','openlist') AND length(trim(d.external_id))=0)
 OR (d.target_type='openlist' AND trim(d.remote_state)<>'verified' AND trim(d.remote_state)<>'verified:range_sample' AND substr(trim(d.remote_state),1,13)<>'verified:hash')
 OR (d.target_type='bilibili' AND (d.remote_state NOT IN ('0','1','-1','-6','-7','-8','-9','-10','-13','-15','-30','-40') OR length(d.external_id)<>12 OR substr(d.external_id,1,2)<>'BV' OR substr(d.external_id,3) GLOB '*[^A-Za-z0-9]*' OR d.external_url<>'https://www.bilibili.com/video/'||d.external_id))
 OR (d.target_type='acfun' AND (substr(d.external_id,1,2)<>'AC' OR length(d.external_id)<=2 OR substr(d.external_id,3) GLOB '*[^0-9]*')))`

func (r Receipt) validate() error {
	if r.VerifiedAt <= 0 || strings.TrimSpace(r.ExternalID) == "" {
		return errors.New("receipt identifier and verification time are required")
	}
	switch r.Platform {
	case "bilibili":
		if !receipts.ValidBVID(r.ExternalID) || r.ExternalURL != "https://www.bilibili.com/video/"+r.ExternalID || !receipts.AcceptedBilibiliState(r.RemoteState) {
			return errors.New("unverified Bilibili receipt")
		}
	case "openlist":
		strength := receipts.OpenListStrength(r.ExternalID, r.RemoteState, true)
		if strength != "hash" && strength != "range_sample" {
			return errors.New("unverified OpenList receipt")
		}
	case "acfun":
		if !acfunID.MatchString(r.ExternalID) {
			return errors.New("invalid AcFun receipt")
		}
	case "telegram", "qq":
	default:
		return fmt.Errorf("unsupported receipt platform %q", r.Platform)
	}
	return nil
}

// RecordSuccess atomically records platform evidence and aggregates the task.
// An uncertain outcome requires an explicitly identified reconciler.
func (s *Store) RecordSuccess(ctx context.Context, id string, receipt Receipt, reconciliation bool) error {
	if err := receipt.validate(); err != nil {
		return err
	}
	if reconciliation && strings.TrimSpace(receipt.ReconciledBy) == "" {
		return errors.New("reconciliation actor is required")
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var platform, status, taskID string
	if err := tx.QueryRowContext(ctx, `SELECT target_type,status,task_id FROM task_deliveries WHERE id=?`, id).Scan(&platform, &status, &taskID); err != nil {
		return err
	}
	if platform != receipt.Platform {
		return errors.New("receipt platform does not match target")
	}
	if status != "running" && !(status == "uncertain" && reconciliation) {
		return fmt.Errorf("cannot settle delivery in %s state", status)
	}
	if status == "running" && reconciliation {
		return errors.New("reconciliation requires an uncertain delivery")
	}
	now := time.Now().UTC().Unix()
	_, err = tx.ExecContext(ctx, `UPDATE task_deliveries SET status='succeeded',external_id=?,external_url=?,remote_state=?,receipt_at=?,reconciled_by=?,error_code='',error_msg='',updated_at=? WHERE id=?`, receipt.ExternalID, receipt.ExternalURL, receipt.RemoteState, receipt.VerifiedAt, receipt.ReconciledBy, now, id)
	if err != nil {
		return err
	}
	if err := aggregateDeliveryState(ctx, tx, taskID, now); err != nil {
		return err
	}
	return tx.Commit()
}

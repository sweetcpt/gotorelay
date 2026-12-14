package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrateRepeatedCleanedTasks(t *testing.T) {
	for _, tc := range []struct {
		name, replace, with string
		reject              bool
	}{
		{"weak receipts stay isolated", "", "", false},
		{"verified history stays cleaned", `"platform":"telegram"`, `"platform":"telegram","external_id":"msg-1"`, false},
		{"different fingerprint", `"request_fingerprint":"fp"`, `"request_fingerprint":"other"`, true},
		{"different source", `"content_id":"x"`, `"content_id":"y"`, true},
		{"active queue", `"state":"completed"`, `"state":"running"`, true},
		{"producer request", `"kind":"forward"`, `"kind":"forward","producer_id":"p","external_key":"key"`, true},
		{"not cleaned", `"status":"cleaned"`, `"status":"done"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			db := filepath.Join(dir, "test.db")
			file := filepath.Join(dir, "task-ledger.json")
			row := func(id string) string {
				return fmt.Sprintf(`{"id":"%s","status":"cleaned","queue":{"state":"completed"},"dedupe_key":"same","request_fingerprint":"fp","task":{"kind":"forward","source":{"site":"x","account":"demo","content_id":"x"}},"deliveries":[{"target_id":"telegram:test","platform":"telegram","status":"done","required":true,"receipt_verified_at":"2026-12-01T01:00:00Z"}]}`, id)
			}
			data := "[" + row("b") + "," + row("a") + "]"
			if tc.replace != "" {
				n := 1
				if !tc.reject {
					n = -1
				}
				data = strings.Replace(data, tc.replace, tc.with, n)
			}
			if err := os.WriteFile(file, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if s != nil {
					s.Close()
				}
			}()
			if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyTaskLedger, Path: file}}); err != nil {
				t.Fatal(err)
			}
			n, err := s.ProjectLegacyTaskLedger(ctx)
			if tc.reject {
				if err == nil {
					t.Fatal("unsafe duplicate accepted")
				}
				if n, e := s.RuntimeRecordCount(); e != nil || n != 0 {
					t.Fatalf("partial migration: %d %v", n, e)
				}
				return
			}
			if err != nil || n != 2 {
				t.Fatalf("migration %d: %v", n, err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if n, err = s.ProjectLegacyTaskLedger(ctx); err != nil || n != 2 {
				t.Fatalf("restart %d: %v", n, err)
			}
			want, queue, receipt := "partial_uncertain", "blocked", "uncertain"
			if tc.replace != "" {
				want, queue, receipt = "cleaned", "completed", "succeeded"
			}
			var count int
			err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM tasks t JOIN task_deliveries d ON t.id=d.task_id WHERE t.status=? AND t.queue_state=? AND d.status=? AND json_extract(t.payload_json,'$.dedupe_key')='same' AND ((t.id='a' AND t.dedupe_key='same') OR (t.id='b' AND t.dedupe_key!='same'))`, want, queue, receipt).Scan(&count)
			if err != nil || count != 2 {
				t.Fatalf("history/receipt mismatch %d: %v", count, err)
			}
			for _, id := range []string{"a", "b"} {
				record, ok, err := s.GetRuntimeRecord(id)
				if err != nil || !ok || len(record.Deliveries) != 1 {
					t.Fatalf("missing record %s after restart: %v", id, err)
				}
				if tc.replace == "" && record.UncertainDeliveryCount() != 1 {
					t.Fatal("missing receipt was promoted to success")
				}
				if tc.replace != "" && (record.Status != "cleaned" || record.Deliveries[0].ExternalID != "msg-1") {
					t.Fatal("lost terminal state or receipt")
				}
			}
			if _, claimed, err := s.ClaimNextRuntimeRecord(time.Now(), time.Minute, false); err != nil || claimed {
				t.Fatalf("historical replay: %t %v", claimed, err)
			}
		})
	}
}

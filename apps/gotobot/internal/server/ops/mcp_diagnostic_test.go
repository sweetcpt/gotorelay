package ops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpdiag"
)

func newDiagnosticFixture(t *testing.T) *MCPReadService {
	t.Helper()
	now := time.Now().UTC().Add(-time.Minute)
	store, err := NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 100)
	if err != nil {
		t.Fatal(err)
	}
	for i, message := range []string{
		"upload timeout token=abcdefghijklmnopqrstuvwxyz0123456789 C:\\private\\cookie.txt",
		"HTTP 429 https://example.invalid/private?secret=yes",
	} {
		if err := store.Add(Event{At: now.Add(time.Duration(i) * time.Second), Source: "delivery", Subject: "task-diag", Stage: "upload", Status: "failed", Platform: "bilibili", Message: message}); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "task-diag", Kind: tasks.KindGet, Status: tasks.StatusFailed, Error: "upload failed password=topsecret /opt/private/file.mp4", CreatedAt: now, UpdatedAt: now.Add(time.Second)}
	record := tasks.RecordForTask(task, "fixture", true)
	record.Deliveries = []tasks.Delivery{{TargetID: "bili", Platform: tasks.PlatformBilibili, Required: true, Status: tasks.DeliveryFailed, Error: "HTTP 503 cookie=private", UpdatedAt: now.Add(2 * time.Second)}}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	d := &Dashboard{store: store, ledger: ledger}
	svc, err := NewMCPReadService(d, "fixture-signing-key-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestDiagnosticLogsSanitizeAndSignPagination(t *testing.T) {
	svc := newDiagnosticFixture(t)
	page, err := svc.QueryLogs(context.Background(), MCPDiagnosticQuery{TimeRange: "7d"}, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("unexpected first page: %+v", page)
	}
	entry := page.Items[0]
	for _, forbidden := range []string{"topsecret", "abcdefghijklmnopqrstuvwxyz0123456789", "example.invalid", "private\\cookie.txt", "/opt/private"} {
		if strings.Contains(strings.ToLower(entry.Summary), strings.ToLower(forbidden)) {
			t.Fatalf("diagnostic summary leaked %q: %+v", forbidden, entry)
		}
	}
	if entry.EventID == "" || entry.CorrelationID == "" || entry.ErrorCode == "" {
		t.Fatalf("missing structured identity/code: %+v", entry)
	}
	if _, err := svc.QueryLogs(context.Background(), MCPDiagnosticQuery{TimeRange: "7d"}, 1, page.NextCursor+"tampered"); err == nil {
		t.Fatal("tampered cursor unexpectedly accepted")
	}
}

func TestDiagnosticRejectsArbitrarySourceAndKeepsDiagnosisSafe(t *testing.T) {
	svc := newDiagnosticFixture(t)
	if _, err := svc.QueryLogs(context.Background(), MCPDiagnosticQuery{Source: "C:\\private\\app.log", TimeRange: "7d"}, 20, ""); !errors.Is(err, ErrMCPInvalidArgument) {
		t.Fatalf("arbitrary source error=%v", err)
	}
	d, err := svc.DiagnoseTask(context.Background(), "task-diag")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "task" || d.Subject != "task-diag" || len(d.Related) == 0 {
		t.Fatalf("unexpected diagnosis: %+v", d)
	}
	for _, entry := range d.Related {
		if strings.Contains(entry.Summary, "topsecret") || strings.Contains(entry.Summary, "/opt/private") || strings.Contains(entry.Summary, "cookie=private") {
			t.Fatalf("diagnosis leaked raw error: %+v", entry)
		}
	}
}

func TestLedgerFailuresAndUnavailablePython(t *testing.T) {
	s := newDiagnosticFixture(t)
	p, err := s.Failures(t.Context(), 10, "")
	if err != nil || p.Total != 1 || p.Items[0].ErrorCode != "delivery_failed" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.ScopedFailures(t.Context(), 10, "", false); !errors.Is(err, errMCPUnavailable) {
		t.Fatal("ledger exposed without task scope")
	}
	if _, err := s.d.ledger.Update("task-diag", func(r *tasks.Record) { r.Status = tasks.StatusDone; r.Deliveries[0].Required = false }); err != nil {
		t.Fatal(err)
	}
	if partial, err := s.Failures(t.Context(), 10, ""); err != nil || partial.Total != 1 {
		t.Fatal("partial failure lost", err)
	}
	q := MCPDiagnosticQuery{Source: "python_monitor_status", TimeRange: "1h"}
	page, err := s.ErrorSummary(t.Context(), q, 10, "")
	if err != nil || len(page.MissingSources) != 1 || page.MissingSources[0] != q.Source {
		t.Fatalf("%+v %v", page, err)
	}
	sources, _ := s.DiagnosticSources(t.Context())
	for _, src := range sources {
		if src.Name == q.Source && !src.Available && src.Freshness == "not_configured" {
			if !strings.Contains(src.Detail, "not configured") || !strings.Contains(src.Detail, "HMAC key") {
				t.Fatalf("missing setup guidance: %+v", src)
			}
			return
		}
	}
	t.Fatal("missing cause")
}

func TestDiagnoseSourceClassifiesFailureWithoutLastError(t *testing.T) {
	svc := newDiagnosticFixture(t)
	state, err := collectors.NewStateStore(filepath.Join(t.TempDir(), "collector.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc.d.collectorState = state
	key := "youtube:fixture"
	if err := state.Save(collectors.CollectorState{SourceKey: key, ConsecutiveFail: 2, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	diagnosis, err := svc.DiagnoseSource(t.Context(), svc.alias("runtime_", key))
	if err != nil {
		t.Fatal(err)
	}
	facts := make(map[string]string)
	for _, fact := range diagnosis.Facts {
		facts[fact.Key] = fact.Value
	}
	for key, want := range map[string]string{
		"safe_error_code": "source_failure", "error_category": "unclassified_source_failure",
		"stage": "poll", "source_type": "collector", "retryable": "false",
	} {
		if facts[key] != want {
			t.Errorf("%s = %q, want %q", key, facts[key], want)
		}
	}
	if !slices.Contains(diagnosis.PossibleCauses, "source_failure_unclassified") || len(diagnosis.SuggestedChecks) == 0 ||
		len(diagnosis.Related) != 1 || diagnosis.Related[0].ErrorCode != "source_failure" {
		t.Fatalf("incomplete source diagnosis: %+v", diagnosis)
	}
}

func TestReconcileComponentVersions(t *testing.T) {
	for _, tc := range []struct {
		name, base, monitor, adapter, want string
		missing                            []string
	}{
		{"all verified", "verified", "verified", "verified", "verified", nil},
		{"monitor unavailable", "verified", "unavailable", "verified", "partial", []string{"components.monitor.release_identity"}},
		{"adapter mismatch wins", "verified", "unavailable", "mismatch", "mismatch", []string{"components.monitor.release_identity", "components.gotorelay-mcp.release_identity"}},
		{"base mismatch remains", "mismatch", "verified", "verified", "mismatch", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			versions := []mcpdiag.ComponentVersion{
				{Component: "monitor", State: tc.monitor},
				{Component: "gotorelay-mcp", State: tc.adapter},
				{Component: "showroom", State: "embedded"},
			}
			status := reconcileComponentVersions(mcpdiag.ReleaseStatus{State: tc.base}, versions)
			if status.State != tc.want || !slices.Equal(status.Missing, tc.missing) || !slices.Equal(status.Components, versions) {
				t.Fatalf("release status = %+v, want state %s and missing %v", status, tc.want, tc.missing)
			}
		})
	}
}

func TestControlledTaskResolution(t *testing.T) {
	for _, decision := range []string{"sent", "not_sent", "acknowledge"} {
		t.Run(decision, func(t *testing.T) {
			s := newDiagnosticFixture(t)
			retry := &dashboardRetryer{}
			s.d.retryer = retry
			path := filepath.Join(t.TempDir(), "retained")
			id := "task-diag"
			alias := s.alias("tgt_", "bili")
			req := mcpaction.Request{Action: "redeliver_target", Object: id, Related: alias}
			_, err := s.d.ledger.Update(id, func(v *tasks.Record) {
				v.Queue.State = tasks.QueueCompleted
				v.ArtifactPaths = []string{path}
				v.Task.Kind = tasks.KindForward
				v.Deliveries = append(v.Deliveries, tasks.Delivery{TargetID: "other", Status: tasks.DeliveryFailed, Required: true, Platform: tasks.PlatformTelegram})
				if decision != "acknowledge" {
					v.Deliveries[0].Status = tasks.DeliveryUncertain
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.PreviewTaskAction(t.Context(), req); !errors.Is(err, mcpaction.ErrSourceMissing) {
				t.Fatalf("missing source %v", err)
			}
			if decision != "acknowledge" {
				if err = os.WriteFile(path, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = s.PreviewTaskAction(t.Context(), req); !errors.Is(err, mcpaction.ErrBlocked) {
					t.Fatalf("uncertain %v", err)
				}
			} else {
				alias = ""
			}
			resolve := mcpaction.Request{Action: "resolve_task", Object: id, Related: alias, Name: decision}
			plan, err := s.PreviewTaskAction(t.Context(), resolve)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.ApplyTaskAction(t.Context(), resolve, plan, "fixture"); err != nil {
				t.Fatal(err)
			}
			if _, err = s.ApplyTaskAction(t.Context(), resolve, plan, "fixture"); !errors.Is(err, mcpaction.ErrConflict) {
				t.Fatal("stale revision", err)
			}
			v, _ := s.d.ledger.Get(id)
			if retry.calls != 0 || v.DeliveriesSettledForManagedCleanup() || v.SuccessfulDeliveryCount() != 0 {
				t.Fatal("manual resolution authorized effects")
			}
			switch decision {
			case "sent":
				if v.Deliveries[0].Status != tasks.DeliveryDone {
					t.Fatal("not reconciled")
				}
			case "acknowledge":
				page, err := s.Failures(t.Context(), 10, "")
				if err != nil || page.Total != 0 || v.Retryable(time.Now()) || !v.AlertAcknowledged {
					t.Fatal("still active", err)
				}
			case "not_sent":
				plan, err = s.PreviewTaskAction(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.ApplyTaskAction(t.Context(), req, plan, "fixture"); err != nil {
					t.Fatal(err)
				}
				if retry.calls != 1 || retry.task.Deliveries[0].Status != tasks.DeliveryPending || retry.task.Deliveries[1].Status != tasks.DeliveryFailed {
					t.Fatal("target isolation")
				}
			}
		})
	}
}

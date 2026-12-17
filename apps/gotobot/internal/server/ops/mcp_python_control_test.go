package ops

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/mcpaction"
)

func pythonControlFixture(t *testing.T) (*PythonMonitorControl, Source, string) {
	t.Helper()
	root := t.TempDir()
	control, err := NewPythonMonitorControl(PythonMonitorControlConfig{
		Enabled: true, Directory: root, Owner: "idol-monitor",
		HMACKey:    "fixture-key-0123456789abcdef-0123456789abcdef",
		RequestTTL: time.Minute, HeartbeatTTL: time.Minute, ResultWait: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	control.now = func() time.Time { return now }
	status := PythonMonitorStatus{
		Version: 1, Owner: "idol-monitor", HeartbeatAt: float64(now.Unix()),
		ConfigRevision: "cfg-0123456789abcdef",
		Sources: []PythonMonitorSourceStatus{{
			Platform: "x", Stream: "timeline", AccountID: "acct", SourceID: "source-1",
		}},
	}
	data, err := control.encode(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "status.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return control, Source{ID: "source-1", Platform: "x", AccountID: "acct", Enabled: true}, root
}

func TestPythonMonitorControlRejectsTamperedOrStaleStatus(t *testing.T) {
	control, _, root := pythonControlFixture(t)
	path := filepath.Join(root, "status.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-2] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := control.status(); err == nil {
		t.Fatal("tampered status must fail closed")
	}
	control, _, _ = pythonControlFixture(t)
	control.now = func() time.Time { return time.Date(2026, 11, 24, 13, 0, 0, 0, time.UTC) }
	if _, err := control.status(); err == nil {
		t.Fatal("stale heartbeat must be unavailable")
	}
}

func TestPythonHeartbeatRetriesAtomicReplacement(t *testing.T) {
	control, _, root := pythonControlFixture(t)
	path := filepath.Join(root, "status.json")
	replacement := filepath.Join(root, "replacement.json")
	status, err := control.status()
	if err != nil {
		t.Fatal(err)
	}
	status.ConfigRevision = "cfg-replaced"
	signed, err := control.encode(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, signed, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	data, err := readPythonHeartbeat(path, func(name string) (*os.File, error) {
		calls++
		if calls == 1 {
			if err := os.Rename(replacement, name); err != nil {
				return nil, err
			}
		}
		return os.Open(name)
	})
	// Windows may lazily resolve the identity from the path. Either the
	// complete new signed file is read immediately or a mismatch is retried.
	if err != nil || calls < 1 || calls > 2 {
		t.Fatalf("heartbeat replacement not recovered: calls=%d err=%v", calls, err)
	}
	var got PythonMonitorStatus
	if err := control.decode(data, &got); err != nil || got.ConfigRevision != status.ConfigRevision {
		t.Fatalf("replacement must retain signed status: %+v %v", got, err)
	}
	other := filepath.Join(root, "other.json")
	if err := os.WriteFile(other, signed, 0o600); err != nil {
		t.Fatal(err)
	}
	calls = 0
	data, err = readPythonHeartbeat(path, func(name string) (*os.File, error) {
		calls++
		if calls == 1 {
			return os.Open(other)
		}
		if calls == 2 {
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
		}
		return os.Open(name)
	})
	if err != nil || calls != 3 || !bytes.Equal(data, signed) {
		t.Fatalf("transient identity or sharing error not recovered: calls=%d err=%v", calls, err)
	}
	calls = 0
	data, err = readPythonHeartbeat(path, func(string) (*os.File, error) {
		calls++
		return os.Open(other)
	})
	if !errors.Is(err, errPythonControlFileReplaced) || data != nil || calls != 4 {
		t.Fatalf("persistent replacement must fail closed and bounded: calls=%d err=%v", calls, err)
	}
}

func TestPythonMonitorControlRunWritesTypedRequestAndReadsSignedResult(t *testing.T) {
	control, source, root := pythonControlFixture(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		requestPath := filepath.Join(root, "requests", "op-1.json")
		deadline := time.Now().Add(time.Second)
		for {
			data, err := os.ReadFile(requestPath)
			if err == nil {
				var request pythonControlRequest
				if control.decode(data, &request) != nil {
					return
				}
				if request.Platform != "x" || request.Stream != "timeline" || request.AccountID != "acct" ||
					request.SourceID != "source-1" || request.RouteRevision != "route-1" {
					return
				}
				_ = os.Rename(requestPath, filepath.Join(root, "claims", "op-1.json"))
				result := pythonControlResult{
					Version: 1, OperationID: "op-1", Owner: "idol-monitor", State: "succeeded",
					FinishedAt: float64(control.now().Unix()), Handled: 1,
				}
				signed, _ := control.encode(result)
				_ = os.WriteFile(filepath.Join(root, "results", "op-1.json"), signed, 0o600)
				return
			}
			if time.Now().After(deadline) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	out, err := control.Run(context.Background(), source, "timeline", "route-1", "op-1")
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if out.State != "succeeded" || out.Handled != 1 || out.Evidence != "python_monitor_signed_result" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestPythonMonitorControlGenericResolutionFailsClosedOnMultipleStreams(t *testing.T) {
	control, source, root := pythonControlFixture(t)
	status := PythonMonitorStatus{
		Version: 1, Owner: "idol-monitor", HeartbeatAt: float64(control.now().Unix()),
		ConfigRevision: "cfg-0123456789abcdef",
		Sources: []PythonMonitorSourceStatus{
			{Platform: "instagram", Stream: "stories", AccountID: "ig", SourceID: "ig-source"},
			{Platform: "instagram", Stream: "feed_reels", AccountID: "ig", SourceID: "ig-source"},
		},
	}
	data, _ := control.encode(status)
	_ = os.WriteFile(filepath.Join(root, "status.json"), data, 0o600)
	source = Source{ID: "ig-source", Platform: "instagram", AccountID: "ig", Enabled: true}
	if _, _, err := control.ResolveSource(source); err == nil {
		t.Fatal("generic run must not guess between stories and feed_reels")
	}
	if _, item, err := control.ResolveStream(source, "stories"); err != nil || item.Stream != "stories" {
		t.Fatalf("typed stream should resolve: %+v %v", item, err)
	}
}

func TestPythonMonitorControlClaimTimeoutIsUncertain(t *testing.T) {
	control, source, root := pythonControlFixture(t)
	control.cfg.ResultWait = 100 * time.Millisecond
	go func() {
		request := filepath.Join(root, "requests", "op-claim.json")
		claim := filepath.Join(root, "claims", "op-claim.json")
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if err := os.Rename(request, claim); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	out, err := control.Run(context.Background(), source, "timeline", "route-1", "op-claim")
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "uncertain" || out.ErrorCode != "python_claimed_outcome_unknown" {
		t.Fatalf("claimed timeout must be uncertain: %+v", out)
	}
}

func TestPythonMonitorControlCrossLanguageOwnerFixture(t *testing.T) {
	python, err := exec.LookPath("python")
	if err != nil {
		python, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("python not available")
	}
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	fixture := filepath.Clean(filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "..", "services", "monitor", "control_owner_fixture.py"))
	// A cross-compiled Linux test may embed the Windows build-host path.
	// go test (and the native test harness) runs in this package directory.
	if _, err := os.Stat(fixture); err != nil {
		fixture, err = filepath.Abs(filepath.Join("..", "..", "..", "..", "..", "services", "monitor", "control_owner_fixture.py"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(fixture); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	key := "fixture-key-0123456789abcdef-0123456789abcdef"
	cmd := exec.Command(python, "-B", fixture, root)
	cmd.Dir = filepath.Dir(fixture)
	cmd.Env = append(os.Environ(), "GOTORELAY_TEST_CONTROL_KEY="+key)
	var processLog bytes.Buffer
	cmd.Stdout = &processLog
	cmd.Stderr = &processLog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	statusPath := filepath.Join(root, "status.json")
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(statusPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("python fixture did not publish status")
		}
		time.Sleep(10 * time.Millisecond)
	}
	control, err := NewPythonMonitorControl(PythonMonitorControlConfig{
		Enabled: true, Directory: root, Owner: "idol-monitor", HMACKey: key,
		RequestTTL: time.Minute, HeartbeatTTL: time.Minute, ResultWait: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	source := Source{ID: "source-1", Platform: "x", AccountID: "acct", Enabled: true}
	out, err := control.Run(context.Background(), source, "timeline", "route-1", "op-cross-language")
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "succeeded" || out.Evidence != "python_monitor_signed_result" {
		t.Fatalf("unexpected cross-language outcome: %+v; python=%s", out, processLog.String())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("python fixture failed: %v; python=%s", err, processLog.String())
	}
}

func TestPythonMonitorSignedScanEvidenceRejectsInvalidCountsAndIDs(t *testing.T) {
	control, _, root := pythonControlFixture(t)
	n := 3
	valid := mcpaction.ScanEvidence{
		Discovered: &n, Accepted: 1, Skipped: 1, Failed: 1, CountsComplete: true,
		TaskIDs: []string{"legacy-social-get-0123456789abcdef0123456789abcdef"},
	}
	for _, tc := range []struct {
		name string
		edit func(*mcpaction.ScanEvidence)
		want string
	}{
		{"valid", func(*mcpaction.ScanEvidence) {}, "failed"},
		{"bad-count", func(s *mcpaction.ScanEvidence) { s.Accepted = -1 }, "uncertain"},
		{"bad-sum", func(s *mcpaction.ScanEvidence) { s.Failed = 2 }, "uncertain"},
		{"bad-id", func(s *mcpaction.ScanEvidence) { s.TaskIDs = []string{"secret-marker"} }, "uncertain"},
		{"duplicate-id", func(s *mcpaction.ScanEvidence) { s.TaskIDs = append(s.TaskIDs, s.TaskIDs[0]) }, "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := valid
			tc.edit(&scan)
			result := pythonControlResult{Version: 1, OperationID: "op-scan", Owner: "idol-monitor", State: "failed",
				ErrorCode: "scan_failed", StartedAt: 100, FinishedAt: 101, Scan: &scan}
			signed, err := control.encode(result)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "results", "op-scan.json")
			if err := os.WriteFile(path, signed, 0600); err != nil {
				t.Fatal(err)
			}
			out, ok := control.readResult(path, "op-scan")
			if !ok || out.State != tc.want {
				t.Fatalf("unexpected result: %+v", out)
			}
			if tc.want == "uncertain" && (out.Scan != nil || out.ErrorCode != "python_result_invalid") {
				t.Fatalf("unsafe evidence: %+v", out)
			}
			if tc.want == "failed" && (out.Scan == nil || out.BusinessStartedAt == nil || out.BusinessStartedAt.Unix() != 100) {
				t.Fatalf("missing evidence: %+v", out)
			}
		})
	}
}

func TestPythonMonitorForwardSignatureBindsExactBody(t *testing.T) {
	control, _, _ := pythonControlFixture(t)
	dashboard := NewDashboard(nil, "")
	dashboard.SetMCPPythonControl(control)
	service := &MCPReadService{d: dashboard, key: "fixture-reader-key"}
	body := []byte(`{"source":{"site":"x","account":"acct"},"text":"fixture"}`)
	mac := hmac.New(sha256.New, []byte(control.cfg.HMACKey))
	_, _ = mac.Write([]byte("op-sign\n"))
	_, _ = mac.Write(body)
	signature := hex.EncodeToString(mac.Sum(nil))
	if err := service.ValidatePythonForwardSignature(context.Background(), "op-sign", body, signature); err != nil {
		t.Fatal(err)
	}
	changed := append([]byte(nil), body...)
	changed[len(changed)-2] ^= 1
	if err := service.ValidatePythonForwardSignature(context.Background(), "op-sign", changed, signature); err == nil {
		t.Fatal("changed body must not authenticate")
	}
}

func TestValidatePythonForwardRequiresActiveClaimSourceAndFrozenRoute(t *testing.T) {
	control, _, root := pythonControlFixture(t)
	registry := NewSourceRegistry(RegistryOptions{})
	registry.sources["source-1"] = Source{
		ID: "source-1", Platform: "x", AccountID: "acct",
		Enabled: true, State: SourceStateApplied,
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetSourceRegistry(registry)
	dashboard.SetMCPPythonControl(control)
	service := &MCPReadService{d: dashboard, key: "fixture-reader-key"}
	planned := tasks.Task{
		Source: tasks.RouteSource{Site: "x", Account: "acct", ContentID: "post-1"},
		Deliveries: []tasks.Delivery{{
			TargetID: "tg-main", DisplayName: "main", Platform: tasks.PlatformTelegram,
			AccountID: "tg-main", Required: true, Status: tasks.DeliveryPending,
			Target: tasks.Target{Kind: tasks.PeerChannel, ID: 123},
		}},
	}
	routeRevision, _, err := service.collectorDeliveryRevision(planned)
	if err != nil {
		t.Fatal(err)
	}
	now := control.now()
	claim := pythonControlRequest{
		Version: 1, OperationID: "op-forward", Owner: "idol-monitor", Action: "run",
		Platform: "x", Stream: "timeline", AccountID: "acct", SourceID: "source-1",
		ConfigRevision: "cfg-0123456789abcdef", RouteRevision: routeRevision,
		IssuedAt: float64(now.Unix()), ExpiresAt: float64(now.Add(30 * time.Second).Unix()),
	}
	signed, err := control.encode(claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "claims", "op-forward.json"), signed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := service.ValidatePythonForward(context.Background(), "op-forward", planned); err != nil {
		t.Fatal(err)
	}
	changed := planned
	changed.Deliveries = append([]tasks.Delivery(nil), planned.Deliveries...)
	changed.Deliveries[0].AccountID = "other"
	if err := service.ValidatePythonForward(context.Background(), "op-forward", changed); err == nil {
		t.Fatal("changed frozen route must be rejected")
	}
	source := registry.sources["source-1"]
	source.Enabled = false
	registry.sources["source-1"] = source
	if err := service.ValidatePythonForward(context.Background(), "op-forward", planned); err == nil {
		t.Fatal("disabled source must be rejected")
	}
}

func TestPythonMonitorUnclaimedTimeoutAtomicallyCancelsRequest(t *testing.T) {
	control, source, root := pythonControlFixture(t)
	control.cfg.ResultWait = 50 * time.Millisecond
	out, err := control.Run(context.Background(), source, "timeline", "route-1", "op-unclaimed")
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "blocked" || out.ErrorCode != "python_owner_no_claim" {
		t.Fatalf("unexpected cancelled timeout: %+v", out)
	}
	if _, err := os.Stat(filepath.Join(root, "requests", "op-unclaimed.json")); !os.IsNotExist(err) {
		t.Fatal("request must be removed from executable queue")
	}
	if _, err := os.Stat(filepath.Join(root, "cancelled", "op-unclaimed.json")); err != nil {
		t.Fatal("cancelled request evidence missing:", err)
	}
}

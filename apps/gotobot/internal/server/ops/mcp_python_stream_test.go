package ops

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// A valid signed claim authorizes one stream, not every media type for the account.
func TestValidatePythonForwardBindsInstagramStream(t *testing.T) {
	control, source, root := pythonControlFixture(t)
	source.Platform = "instagram"
	source.State = SourceStateApplied
	registry := NewSourceRegistry(RegistryOptions{})
	registry.sources[source.ID] = source
	dashboard := NewDashboard(nil, "")
	dashboard.SetSourceRegistry(registry)
	dashboard.SetMCPPythonControl(control)
	service := &MCPReadService{d: dashboard, key: "fixture-reader-key"}
	now := control.now()
	status := PythonMonitorStatus{Version: 1, Owner: "idol-monitor", HeartbeatAt: float64(now.Unix()), ConfigRevision: "cfg-0123456789abcdef", Sources: []PythonMonitorSourceStatus{
		{Platform: "instagram", Stream: "stories", AccountID: source.AccountID, SourceID: source.ID},
		{Platform: "instagram", Stream: "feed_reels", AccountID: source.AccountID, SourceID: source.ID},
	}}
	encoded, err := control.encode(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "status.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		stream, url, id string
		allowed         bool
	}{
		{"stories", "https://www.instagram.com/stories/acct/123456/", "123456", true},
		{"stories", "https://www.instagram.com/reel/AbC123/", "AbC123", false},
		{"feed_reels", "https://www.instagram.com/p/AbC123/", "AbC123", true},
		{"feed_reels", "https://www.instagram.com/reel/AbC123/", "AbC123", true},
		{"feed_reels", "https://www.instagram.com/stories/acct/123456/", "123456", false},
	} {
		planned := tasks.Task{URL: tc.url, Source: tasks.RouteSource{Site: source.Platform, Account: source.AccountID, ContentID: tc.id}, Deliveries: []tasks.Delivery{{TargetID: "tg-main", DisplayName: "main", Platform: tasks.PlatformTelegram, AccountID: "tg-main", Required: true, Status: tasks.DeliveryPending, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 123}}}}
		revision, _, err := service.collectorDeliveryRevision(planned)
		if err != nil {
			t.Fatal(err)
		}
		claim := pythonControlRequest{Version: 1, OperationID: "op-stream", Owner: "idol-monitor", Action: "run", Platform: source.Platform, Stream: tc.stream, AccountID: source.AccountID, SourceID: source.ID, ConfigRevision: status.ConfigRevision, RouteRevision: revision, IssuedAt: float64(now.Unix()), ExpiresAt: float64(now.Add(30 * time.Second).Unix())}
		body, err := control.encode(claim)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "claims", "op-stream.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		err = service.ValidatePythonForward(context.Background(), "op-stream", planned)
		if (err == nil) != tc.allowed {
			t.Errorf("stream %s media %s: allowed=%v, want %v (%v)", tc.stream, tc.id, err == nil, tc.allowed, err)
		}
	}
}

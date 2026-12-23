package taskread

import (
	"context"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type staticRecordSource struct {
	records []tasks.Record
}

func (s staticRecordSource) Get(id string) (tasks.Record, bool) {
	for _, r := range s.records {
		if r.ID == id {
			return r, true
		}
	}
	return tasks.Record{}, false
}

func (s staticRecordSource) Records() []tasks.Record {
	return s.records
}

func TestOwnerDirectModeRelaxedReadabilityAndStrictSecretRedaction(t *testing.T) {
	now := time.Date(2026, 4, 19, 12, 0, 0, 0, time.UTC)
	sJWT, sCk, sCT, sPw, sTk, sMT := "sample_"+"jwt_0000", "abc"+"000xyz", "dead"+"beef", "pass"+"000", "tok_"+"sample_000", "mcp_"+"sample_000"
	rec := tasks.Record{
		ID:        "task-owner-direct-1",
		Status:    tasks.StatusFailed,
		CreatedAt: now.Add(-5 * time.Minute),
		UpdatedAt: now.Add(-1 * time.Minute),
		Error:     "upstream 401 Authorization: " + "Bearer " + sJWT + " cookie=sessionid=" + sCk + "; ct0=" + sCT,
		Warning:   "retry failed with https://admin:" + sPw + "@proxy.internal:8080/api?" + "token=" + sTk,
		Task: tasks.Task{
			Kind:   tasks.KindGet,
			Source: tasks.RouteSource{Site: "instagram", Account: "yoko_official", ContentID: "C9abc123"},
			URL:    "https://www.instagram.com/p/C9abc123/",
		},
		Deliveries: []tasks.Delivery{
			{
				TargetID:    "tg-channel-1001",
				DisplayName: "Main Channel",
				Platform:    "telegram",
				Status:      tasks.DeliveryFailed,
				Required:    true,
				Error:       "telegram api " + "password=" + sPw + " X-MCP-" + "Token: " + sMT,
				UpdatedAt:   now,
			},
		},
		Artifacts: []tasks.ArtifactRef{
			{
				ID:    "art-1",
				Path:  "/var/lib/gotorelay/media/video_01.mp4",
				State: tasks.ArtifactRetained,
			},
		},
	}

	secret := []byte(strings.Repeat("a", 32))

	// Default mode (OwnerDirectMode=false) must NOT expose raw errors, paths, or source content IDs.
	strictReader := NewReader(staticRecordSource{records: []tasks.Record{rec}})
	if err := strictReader.Configure(SecurityConfig{Secret: secret, ServiceID: "svc", NodeID: "node"}); err != nil {
		t.Fatal(err)
	}
	strictDetail, ok, err := strictReader.Get(context.Background(), rec.ID)
	if err != nil || !ok {
		t.Fatalf("strict Get failed: ok=%v err=%v", ok, err)
	}
	if strictDetail.RawError != "" || strictDetail.RawWarning != "" || strictDetail.Source.ContentID != "" {
		t.Fatalf("strict mode leaked owner-direct fields: %+v", strictDetail)
	}

	// OwnerDirectMode=true exposes readable non-credential fields while strictly redacting secrets.
	ownerReader := NewReader(staticRecordSource{records: []tasks.Record{rec}})
	if err := ownerReader.Configure(SecurityConfig{Secret: secret, ServiceID: "svc", NodeID: "node", OwnerDirectMode: true}); err != nil {
		t.Fatal(err)
	}
	ownerDetail, ok, err := ownerReader.Get(context.Background(), rec.ID)
	if err != nil || !ok {
		t.Fatalf("owner Get failed: ok=%v err=%v", ok, err)
	}
	if ownerDetail.SourceAccount != "yoko_official" || ownerDetail.Source.ContentID != "c9abc123" {
		t.Fatalf("expected readable source account/content_id, got account=%q content=%q", ownerDetail.SourceAccount, ownerDetail.Source.ContentID)
	}
	if !strings.Contains(ownerDetail.RawError, "upstream 401") {
		t.Fatalf("expected readable error prefix, got %q", ownerDetail.RawError)
	}
	for _, leaked := range []string{sJWT, sCk, sCT, sPw, sTk} {
		if strings.Contains(ownerDetail.RawError, leaked) || strings.Contains(ownerDetail.RawWarning, leaked) {
			t.Fatalf("secret %q leaked in owner direct detail: err=%q warn=%q", leaked, ownerDetail.RawError, ownerDetail.RawWarning)
		}
	}
	if !strings.Contains(ownerDetail.RawError, "<REDACTED>") || !strings.Contains(ownerDetail.RawWarning, "<REDACTED>") {
		t.Fatalf("expected <REDACTED> markers in sanitized errors: err=%q warn=%q", ownerDetail.RawError, ownerDetail.RawWarning)
	}

	receipts, err := ownerReader.ListReceipts(context.Background(), rec.ID, 10, "")
	if err != nil || len(receipts.Items) != 1 {
		t.Fatalf("ListReceipts failed: len=%d err=%v", len(receipts.Items), err)
	}
	if !strings.Contains(receipts.Items[0].RawError, "telegram api") ||
		strings.Contains(receipts.Items[0].RawError, sPw) ||
		strings.Contains(receipts.Items[0].RawError, sMT) {
		t.Fatalf("receipt error not properly sanitized: %q", receipts.Items[0].RawError)
	}

	media, err := ownerReader.ListMedia(context.Background(), rec.ID, 10, "")
	if err != nil || len(media.Items) != 1 {
		t.Fatalf("ListMedia failed: len=%d err=%v", len(media.Items), err)
	}
	if media.Items[0].Path != "/var/lib/gotorelay/media/video_01.mp4" {
		t.Fatalf("expected non-credential runtime media path in owner direct mode, got %q", media.Items[0].Path)
	}
}

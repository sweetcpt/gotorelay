package store

import (
	"gotobot/internal/media"
	"path/filepath"
	"testing"
)

func TestInterruptedRecordingSizeRequiresReview(t *testing.T) {
	s := newSessionTestStore(t)
	ctx := t.Context()
	r := media.CompletedRecording{Site: "showroom", Account: "demo", ContentID: "live", Path: filepath.Join(t.TempDir(), "partial.ts")}
	if ok, err := s.ReserveRecording(ctx, r); !ok || err != nil {
		t.Fatal(err)
	}
	r.Size = 12345
	if err := s.InterruptRecording(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetRecording(ctx, media.StreamlinkRequest{Site: r.Site, Account: r.Account, ContentID: r.ContentID})
	if err != nil || !ok || got.State != media.RecordingInterrupted || got.Recording.Size != r.Size {
		t.Fatalf("state=%v size=%d err=%v", got.State, got.Recording.Size, err)
	}
}

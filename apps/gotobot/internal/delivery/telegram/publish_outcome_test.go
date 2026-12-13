package telegram

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

func TestPublishOutcomeSeparatesRejectionFromLostReceipt(t *testing.T) {
	for _, tt := range []struct {
		name      string
		err       error
		uncertain bool
	}{
		{"accepted", nil, false},
		{"rejected media", tgerr.New(400, "MEDIA_INVALID"), false},
		{"forbidden", tgerr.New(403, "CHAT_WRITE_FORBIDDEN"), false},
		{"flood wait", tgerr.New(420, "FLOOD_WAIT_3"), false},
		{"wrapped rejection", fmt.Errorf("publish: %w", tgerr.New(400, "MEDIA_EMPTY")), false},
		{"timeout", context.DeadlineExceeded, true},
		{"canceled in flight", context.Canceled, true},
		{"server error", tgerr.New(500, "INTERNAL"), true},
		{"duplicate random id", tgerr.New(400, "RANDOM_ID_DUPLICATE"), true},
		{"untyped transport error", errors.New("connection closed"), true},
		{"error text is not rejection evidence", errors.New("read failed near MEDIA_INVALID"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyPublishError(tt.err)
			if delivery.IsUncertain(got) != tt.uncertain {
				t.Fatalf("classification = %v, want uncertain=%t", got, tt.uncertain)
			}
			if !tt.uncertain && got != tt.err {
				t.Fatalf("confirmed result was changed: got %v, want %v", got, tt.err)
			}
		})
	}
}

func TestAlbumFallbackRequiresTypedCompatibilityRejection(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{tgerr.New(400, "MEDIA_EMPTY"), true},
		{fmt.Errorf("publish: %w", tgerr.New(400, "MEDIA_INVALID")), true},
		{tgerr.New(500, "MEDIA_INVALID"), false},
		{errors.New("transport failed: MEDIA_INVALID"), false},
		{context.DeadlineExceeded, false},
	} {
		if got := isAlbumCompatibilityError(tt.err); got != tt.want {
			t.Fatalf("isAlbumCompatibilityError(%v) = %t, want %t", tt.err, got, tt.want)
		}
	}
}

// Exercise a real client publish entry point with an in-process RPC invoker.
// This catches losing the classification at the boundary used by the worker.
func TestExternalMediaPublishLostReceiptIsUncertain(t *testing.T) {
	for _, tt := range []struct {
		name      string
		err       error
		uncertain bool
	}{
		{"lost receipt", context.DeadlineExceeded, true},
		{"definite rejection", tgerr.New(403, "CHAT_WRITE_FORBIDDEN"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			invoker := &stubInvoker{errs: []error{tt.err}}
			api := tg.NewClient(invoker)
			client := &Client{api: api, sender: message.NewSender(api)}
			err := client.SendExternalURL(context.Background(), tasks.Target{Kind: tasks.PeerChat, ID: 1}, "https://example.invalid/media.mp4", false)
			if err == nil || delivery.IsUncertain(err) != tt.uncertain {
				t.Fatalf("publish outcome = %v, want uncertain=%t", err, tt.uncertain)
			}
			if invoker.calls != 1 {
				t.Fatalf("RPC attempts = %d, want one (no blind replay)", invoker.calls)
			}
		})
	}
}

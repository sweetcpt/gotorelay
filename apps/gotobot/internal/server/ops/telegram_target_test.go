package ops

import "testing"

func TestTelegramChannelTargetNormalizesBotAPIChannelID(t *testing.T) {
	target := TelegramChannelTarget(TelegramTarget{ChatID: -1001234567890, DisplayName: "history"})
	if target.ID != 1234567890 {
		t.Fatalf("MTProto channel ID = %d, want 1234567890", target.ID)
	}
	if target.Title != "history" {
		t.Fatalf("title = %q", target.Title)
	}
}

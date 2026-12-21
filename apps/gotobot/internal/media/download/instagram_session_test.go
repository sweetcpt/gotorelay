package download

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/security/cookiepool"
)

func TestInstagramSessionGatePersistsPause(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "instagram-session.json")
	gate, err := newInstagramSessionGate(statePath, "main", time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := gate.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := gate.pause(cookiepool.OutcomeRiskStop); err != nil {
		t.Fatal(err)
	}
	gate.release()

	blocked, err := newInstagramSessionGate(statePath, "main", time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := blocked.acquire(context.Background()); err == nil {
		blocked.release()
		t.Fatal("paused Instagram session was automatically resumed")
	}
}

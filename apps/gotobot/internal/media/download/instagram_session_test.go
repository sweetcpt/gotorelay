package download

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/security/cookiepool"
)

func TestInstagramSessionGatePersistsPauseAndRequiresGenerationBump(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "instagram-session.json")
	gate, err := newInstagramSessionGate(statePath, "main", 0, time.Millisecond, time.Millisecond)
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

	blocked, err := newInstagramSessionGate(statePath, "main", 0, time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := blocked.acquire(context.Background()); err == nil {
		blocked.release()
		t.Fatal("paused Instagram session was automatically resumed")
	}

	recovered, err := newInstagramSessionGate(statePath, "main", 1, time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := recovered.acquire(context.Background()); err != nil {
		t.Fatalf("explicit generation bump did not recover session: %v", err)
	}
	recovered.release()
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state instagramSessionState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.Status != "ready" || state.ResumeGeneration != 1 {
		t.Fatalf("recovered state = %#v", state)
	}
}

func TestInstagramSessionGateSerializesProcesses(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "instagram-session.json")
	first, err := newInstagramSessionGate(statePath, "main", 0, time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newInstagramSessionGate(statePath, "main", 0, time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer first.release()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := second.acquire(ctx); err == nil {
		second.release()
		t.Fatal("second Instagram process acquired the same session concurrently")
	}
}

func TestInstagramSessionGatePersistsReadyGenerationBeforeFuturePause(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "instagram-session.json")
	gate, err := newInstagramSessionGate(statePath, "main", 3, time.Millisecond, time.Millisecond)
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

	sameGeneration, err := newInstagramSessionGate(statePath, "main", 3, time.Millisecond, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameGeneration.acquire(context.Background()); err == nil {
		sameGeneration.release()
		t.Fatal("a previously configured generation incorrectly recovered a later pause")
	}
}

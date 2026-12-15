package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectLegacyInstagramPoolStatePreservesPauseGenerationAndClaims(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := Open(ctx, filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cookieDir := filepath.Join(root, "cookies")
	if err := os.MkdirAll(cookieDir, 0700); err != nil {
		t.Fatal(err)
	}
	cookie := ".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t12345\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"
	if err := os.WriteFile(filepath.Join(cookieDir, "a.cookies"), []byte(cookie), 0600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "pool.json")
	statePath := filepath.Join(root, "pool-state.json")
	manifest := map[string]any{"cookie_dir": cookieDir, "state_file": statePath, "resume_generation": 2, "accounts": []map[string]any{{"id": "a", "cookie": "a.cookies", "resume_generation": 3}}, "bindings": map[string]string{"creator": "a"}}
	manifestRaw, _ := json.Marshal(manifest)
	if err := os.WriteFile(manifestPath, manifestRaw, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("12345"))
	fingerprint := hex.EncodeToString(digest[:])
	nextRequest := float64(time.Now().Add(30 * time.Second).Unix())
	discovery := sha256.Sum256([]byte("discover:creator:stories"))
	state := map[string]any{"version": 1, "generation": 2, "pause": "rate_limited", "in_flight": nil, "next_request": nextRequest,
		"accounts":    map[string]any{"a": map[string]any{"generation": 3, "blocked": false, "login": fingerprint, "last_outcome": "ok", "last_success": float64(time.Now().Unix()), "last_used": float64(time.Now().Unix())}},
		"discoveries": map[string]float64{hex.EncodeToString(discovery[:]): float64(time.Now().Unix())}}
	stateRaw, _ := json.Marshal(state)
	if err := os.WriteFile(statePath, stateRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyInstagramPoolManifest, Path: manifestPath}, {Kind: LegacyInstagramPoolState, Path: statePath}}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ProjectLegacyInstagramPoolManifest(ctx); err != nil || n != 1 {
		t.Fatalf("manifest projection count=%d err=%v", n, err)
	}
	if n, err := db.ProjectLegacyInstagramPoolState(ctx); err != nil || n != 1 {
		t.Fatalf("state projection count=%d err=%v", n, err)
	}
	pool, err := db.GetPlatformSession(ctx, "instagram_shared")
	if err != nil || pool.Status != "paused" || pool.Generation != 2 || pool.PauseReason != "rate_limited" {
		t.Fatalf("pool risk stop not preserved: %+v err=%v", pool, err)
	}
	account, err := db.GetPlatformAccount(ctx, "instagram_shared", "a")
	if err != nil || account.Fingerprint != fingerprint || account.Generation != 3 || account.Status != "active" || account.LastOutcome != "ok" {
		t.Fatalf("account identity/state not preserved: %+v err=%v", account, err)
	}
	runtime, err := db.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil || runtime.Interrupted || runtime.NextRequestAt <= time.Now().UnixNano() {
		t.Fatalf("pool cooldown not preserved: %+v err=%v", runtime, err)
	}
	var discoveries int
	if err := db.read.QueryRowContext(ctx, `SELECT count(*) FROM platform_session_discoveries WHERE pool_name='instagram_shared'`).Scan(&discoveries); err != nil || discoveries != 1 {
		t.Fatalf("discovery claims=%d err=%v", discoveries, err)
	}
}

func TestProjectLegacyInstagramPoolStateQuarantinesInFlightAndGenerationMismatch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := Open(ctx, filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cookieDir := filepath.Join(root, "cookies")
	if err := os.MkdirAll(cookieDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "a.cookies"), []byte(".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t12345\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifestPath, statePath := filepath.Join(root, "pool.json"), filepath.Join(root, "pool-state.json")
	manifestRaw, _ := json.Marshal(map[string]any{"cookie_dir": cookieDir, "state_file": statePath, "resume_generation": 4, "accounts": []map[string]any{{"id": "a", "cookie": "a.cookies", "resume_generation": 2}}, "bindings": map[string]string{"creator": "a"}})
	stateRaw := []byte(`{"version":1,"generation":3,"pause":"","in_flight":{"account":"a","operation":"abc"},"next_request":0,"accounts":{"a":{"generation":1,"blocked":true,"last_outcome":"auth_expired"}},"discoveries":{}}`)
	if err := os.WriteFile(manifestPath, manifestRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyInstagramPoolManifest, Path: manifestPath}, {Kind: LegacyInstagramPoolState, Path: statePath}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProjectLegacyInstagramPoolManifest(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProjectLegacyInstagramPoolState(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := db.GetPlatformSession(ctx, "instagram_shared")
	if err != nil || pool.Status != "paused" || pool.Generation != 3 || pool.PauseReason != "interrupted" {
		t.Fatalf("pool interruption/generation review lost: %+v err=%v", pool, err)
	}
	runtime, err := db.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil || !runtime.Interrupted {
		t.Fatalf("interrupted claim not quarantined: %+v err=%v", runtime, err)
	}
	account, err := db.GetPlatformAccount(ctx, "instagram_shared", "a")
	if err != nil || account.Status != "paused" || account.Generation != 1 || account.PauseReason != "auth_expired" {
		t.Fatalf("blocked account state lost: %+v err=%v", account, err)
	}
}

package melink

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDeviceUUIDIsStableAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "melink-device.json")
	first, err := EnsureDeviceUUID(path)
	if err != nil {
		t.Fatalf("first EnsureDeviceUUID: %v", err)
	}
	second, err := EnsureDeviceUUID(path)
	if err != nil {
		t.Fatalf("second EnsureDeviceUUID: %v", err)
	}
	if first == "" || first != second || !strings.Contains(first, "-") {
		t.Fatalf("device UUIDs = %q and %q", first, second)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat device state: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("device state permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestEnsureDeviceUUIDPreservesIOSPrefixedUUID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "melink-device.json")
	const want = "ios_b319a215-6a77-4886-acfd-c070db7c65e3"
	if err := os.WriteFile(path, []byte(`{"device_uuid":"`+want+`"}`), 0o600); err != nil {
		t.Fatalf("write device state: %v", err)
	}
	got, err := EnsureDeviceUUID(path)
	if err != nil {
		t.Fatalf("EnsureDeviceUUID: %v", err)
	}
	if got != want {
		t.Fatalf("device UUID = %q, want %q", got, want)
	}
}

func TestDeviceUUIDCorruptionIsQuarantinedWithoutReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "melink-device.json")
	if err := os.WriteFile(path, []byte(`{"device_uuid":`), 0o600); err != nil {
		t.Fatalf("write corrupt device state: %v", err)
	}
	if _, err := EnsureDeviceUUID(path); err == nil {
		t.Fatal("EnsureDeviceUUID accepted corrupt state")
	}
	matches, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("corrupt quarantine files = %v, err = %v", matches, err)
	}
}

func TestResetDeviceUUIDRequiresExplicitPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "melink-device.json")
	first, err := EnsureDeviceUUID(path)
	if err != nil {
		t.Fatalf("EnsureDeviceUUID: %v", err)
	}
	second, err := ResetDeviceUUID(path)
	if err != nil {
		t.Fatalf("ResetDeviceUUID: %v", err)
	}
	if first == second {
		t.Fatal("ResetDeviceUUID did not change the device UUID")
	}
}

package datadir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStreamLedgerMergeLeavesCorruptInputsUntouched(t *testing.T) {
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "snapshot.json")
	target := filepath.Join(dir, "target.json")
	for _, pair := range [][2]string{
		{"[", "[{}]"},
		{"[]", "[{\"id\":\"valid\"},"},
	} {
		if err := os.WriteFile(target, []byte(pair[0]), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapshot, []byte(pair[1]), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := mergeLedgerFile(snapshot, target); err == nil {
			t.Fatalf("accepted invalid ledger pair %q", pair)
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != pair[0] {
			t.Fatalf("target changed to %q, error %v", data, err)
		}
	}
}

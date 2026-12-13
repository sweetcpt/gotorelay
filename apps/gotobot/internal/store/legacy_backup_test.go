package store

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSnapshotLegacyCreatesIndependentPrivateCopies(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.json")
	if err := os.WriteFile(source, []byte(`[{"id":"one"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	backup, err := SnapshotLegacy(context.Background(), filepath.Join(root, "backups"), []LegacySource{{Kind: LegacyTaskLedger, Path: source}})
	if err != nil {
		t.Fatal(err)
	}
	if len(backup.Sources) != 1 {
		t.Fatalf("sources=%d", len(backup.Sources))
	}
	if err := os.WriteFile(source, []byte(`[]`), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backup.Sources[0].Path)
	if err != nil || string(data) != `[{"id":"one"}]` {
		t.Fatalf("snapshot contents %q err=%v", data, err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{backup.Directory, backup.Sources[0].Path} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0077 != 0 {
				t.Fatalf("insecure permissions: %v", info.Mode().Perm())
			}
		}
	}
}

func TestSnapshotLegacyRejectsDuplicateKindAndSymlink(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.WriteFile(source, []byte(`[]`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := SnapshotLegacy(context.Background(), filepath.Join(root, "backups"), []LegacySource{{Kind: LegacyTaskLedger, Path: source}, {Kind: LegacyTaskLedger, Path: source}})
	if err == nil {
		t.Fatal("duplicate source kind accepted")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(source, link); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	if _, err := SnapshotLegacy(context.Background(), filepath.Join(root, "backups"), []LegacySource{{Kind: LegacyTaskLedger, Path: link}}); err == nil {
		t.Fatal("symbolic link accepted")
	}
}

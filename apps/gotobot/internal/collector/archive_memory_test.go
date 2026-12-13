package collectors

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestArchiveLoadDoesNotDuplicateWholeJSONFileInMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.json")
	writeLargeArchiveFixture(t, path, 4096, 4096)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	store, err := NewArchiveStore(ArchiveConfig{Path: path})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(store)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 28<<20 {
		t.Fatalf("archive load allocated %d bytes, want <= %d without a whole-file JSON copy", allocated, 28<<20)
	}
}

func writeLargeArchiveFixture(t *testing.T, path string, entries, textBytes int) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := bufio.NewWriterSize(file, 256*1024)
	if err := writer.WriteByte('{'); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("x", textBytes)
	for i := 0; i < entries; i++ {
		if i > 0 {
			if err := writer.WriteByte(','); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fmt.Fprintf(writer, `%q:{"id":%q,"external_key":%q,"text":%q,"status":"baseline"}`, fmt.Sprintf("key-%05d", i), fmt.Sprintf("id-%05d", i), fmt.Sprintf("key-%05d", i), payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.WriteByte('}'); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

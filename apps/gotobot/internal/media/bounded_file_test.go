package media

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReadBoundedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, []byte("1234"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadBoundedFile(path, 4)
	if err != nil || string(data) != "1234" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if _, err = ReadBoundedFile(path, 3); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversize err=%v", err)
	}
}

// A sparse fixture must be rejected after limit+1 bytes, including concurrent readers.
func TestReadBoundedFileConcurrentSparse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(2 << 30)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("sparse fixture: %v %v", err, closeErr)
	}
	const readers = 8
	const limit = 64 << 10
	results := make(chan error, readers)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range readers {
		go func() {
			_, err := ReadBoundedFile(path, limit)
			results <- err
		}()
	}
	for range readers {
		if err := <-results; !errors.Is(err, ErrFileTooLarge) {
			t.Fatalf("oversize: %v", err)
		}
	}
	runtime.ReadMemStats(&after)
	// Total allocations bound the live bytes attributable to these reads.
	if n := after.TotalAlloc - before.TotalAlloc; n > 32<<20 {
		t.Fatalf("unexpected allocation: %d", n)
	}
}

package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"sync"
	"testing"
)

func TestCopyStreamConcurrentHashingBoundedMemory(t *testing.T) {
	const (
		workers  = 8
		fileSize = 4 << 20 // 4 MiB per worker (32 MiB total processed concurrently)
	)
	payload := bytes.Repeat([]byte("gotorelay-stream-hash-payload-01"), fileSize/32)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := sha256.New()
			n, err := CopyStream(t.Context(), h, bytes.NewReader(payload))
			if err != nil {
				errs <- err
				return
			}
			if n != int64(len(payload)) {
				t.Errorf("copied %d bytes, want %d", n, len(payload))
				return
			}
			if got := hex.EncodeToString(h.Sum(nil)); got != wantHex {
				t.Errorf("hash mismatch: got %s, want %s", got, wantHex)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	runtime.ReadMemStats(&after)
	// TotalAlloc across 8x4 MiB streaming hashes must stay far below 32 MiB
	// because CopyStream reuses 256 KiB pooled buffers instead of reading whole files.
	allocDelta := after.TotalAlloc - before.TotalAlloc
	const maxAllowedAlloc = 8 << 20
	if allocDelta > maxAllowedAlloc {
		t.Fatalf("concurrent CopyStream allocated %d bytes (> %d limit)", allocDelta, maxAllowedAlloc)
	}
}

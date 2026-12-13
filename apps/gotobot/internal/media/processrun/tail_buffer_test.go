package processrun

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestTailBufferRetainsBytesAcrossWrites(t *testing.T) {
	for _, limit := range []int{1, 5, 16} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			tail := newTailBuffer(limit)
			var output []byte
			for _, chunk := range [][]byte{
				nil, []byte("abc"), {0xff, 0x00}, []byte("defg"),
				[]byte("hij"), []byte("abcdefghijklmnop"), []byte("qrst"),
				[]byte("uvwxyz01234567890123456789"), {0x80}, nil,
			} {
				snapshot := tail.String()
				n, err := tail.Write(chunk)
				if n != len(chunk) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
				}
				if snapshot != string(output) {
					t.Fatalf("previous snapshot changed to %q, want %q", snapshot, output)
				}
				output = append(output, chunk...)
				if len(output) > limit {
					output = output[len(output)-limit:]
				}
				if got := tail.String(); got != string(output) {
					t.Fatalf("after %q got %q, want %q", chunk, got, output)
				}
			}
		})
	}
}

func TestTailBufferOwnsWrittenBytes(t *testing.T) {
	tail := newTailBuffer(5)
	chunk := []byte("abcdef")
	_, _ = tail.Write(chunk)
	clear(chunk)
	if got := tail.String(); got != "bcdef" {
		t.Fatalf("reusing the input changed the tail to %q", got)
	}
}
func TestTailBufferSnapshotsAreAtomic(t *testing.T) {
	tail := newTailBuffer(5)
	_, _ = tail.Write([]byte("abcab"))
	var writers sync.WaitGroup
	for range 2 {
		writers.Go(func() {
			for range 1000 {
				_, _ = tail.Write([]byte("cab"))
			}
		})
	}
	for range 1000 {
		if got := tail.String(); got != "abcab" {
			t.Errorf("snapshot contains a partial write: %q", got)
			break
		}
	}
	writers.Wait()
}

func TestTailBufferSnapshotUsesOneAllocation(t *testing.T) {
	const limit = 64 * 1024
	tail := newTailBuffer(limit)
	_, _ = tail.Write(bytes.Repeat([]byte("a"), limit))
	_, _ = tail.Write([]byte("b")) // The snapshot crosses the ring boundary.
	var snapshot string
	allocations := testing.AllocsPerRun(100, func() { snapshot = tail.String() })
	if len(snapshot) != limit || snapshot[limit-1] != 'b' {
		t.Fatal("snapshot returned the wrong tail")
	}
	if allocations > 1 {
		t.Fatalf("snapshot allocated %v times, want at most one", allocations)
	}
}

func BenchmarkTailBufferWrite(b *testing.B) {
	for _, limit := range []int{64 * 1024, 1024 * 1024} {
		for _, chunkBytes := range []int{256, 4096, 32 * 1024} {
			b.Run(fmt.Sprintf("limit_%d/chunk_%d", limit, chunkBytes), func(b *testing.B) {
				tail := newTailBuffer(limit)
				_, _ = tail.Write([]byte(strings.Repeat("p", limit)))
				chunk := bytes.Repeat([]byte("x"), chunkBytes)
				b.SetBytes(int64(chunkBytes))
				b.ReportAllocs()
				for b.Loop() {
					_, _ = tail.Write(chunk)
				}
			})
		}
	}
}

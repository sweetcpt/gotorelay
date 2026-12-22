package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
)

func newBenchConfig(upstreamURL string) (*config.Config, error) {
	return config.NewForTest(upstreamURL, "synthetic-token")
}

func newBenchClient(cfg *config.Config) *gotobotclient.Client {
	return gotobotclient.New(cfg)
}

func BenchmarkAdapterCall(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(taskEnvelope))
	}))
	defer upstream.Close()

	cfg, err := newBenchConfig(upstream.URL)
	if err != nil {
		b.Fatal(err)
	}
	server := NewServer(newBenchClient(cfg))
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(context.Background(), st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer session.Close()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "relay_tasks",
			Arguments: map[string]any{"view": "detail", "task_id": "task-001"},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkConcurrent10(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(taskEnvelope))
	}))
	defer upstream.Close()
	cfg, _ := newBenchConfig(upstream.URL)
	server := NewServer(newBenchClient(cfg))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		for j := 0; j < 10; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, ct := mcp.NewInMemoryTransports()
				go func() { _ = server.Run(context.Background(), st) }()
				client := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, nil)
				session, err := client.Connect(context.Background(), ct, nil)
				if err != nil {
					return
				}
				defer session.Close()
				_, _ = session.CallTool(context.Background(), &mcp.CallToolParams{
					Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": "task-001"},
				})
			}()
		}
		wg.Wait()
	}
}

func TestRSSSnapshot(t *testing.T) {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("HeapAlloc=%d KiB Sys=%d KiB Goroutines=%d NumGC=%d",
		m.HeapAlloc/1024, m.Sys/1024, runtime.NumGoroutine(), m.NumGC)
}

package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gotobot/internal/media/processrun"
)

func TestBiliupWrapperWaitsForSharedProcessBudget(t *testing.T) {
	t.Setenv("GOTORELAY_BUDGET_HELPER", "1")
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("GOTORELAY_BUDGET_MARKER", marker)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(done)
		_, _ = processrun.RunWithOptions(ctx, processrun.Options{ResourceWeight: 60, OnOutput: func([]byte) { once.Do(func() { close(started) }) }}, os.Args[0], "-test.run=^TestBudgetProcessHelper$", "--", "hold")
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("budget holder did not start")
	}
	waitCtx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err := runBiliupUpload(waitCtx, os.Args[0], "-test.run=^TestBudgetProcessHelper$", "--", "mark")
	stop()
	cancel()
	<-done
	if err == nil {
		t.Fatal("blocked wrapper unexpectedly succeeded")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("upload process started without budget: %v", err)
	}
}

func TestBudgetProcessHelper(t *testing.T) {
	if os.Getenv("GOTORELAY_BUDGET_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) {
			switch os.Args[i+1] {
			case "hold":
				fmt.Println("ready")
				time.Sleep(10 * time.Second)
				os.Exit(0)
			case "mark":
				if err := os.WriteFile(os.Getenv("GOTORELAY_BUDGET_MARKER"), []byte("started"), 0600); err != nil {
					os.Exit(2)
				}
				os.Exit(0)
			}
		}
	}
	os.Exit(2)
}

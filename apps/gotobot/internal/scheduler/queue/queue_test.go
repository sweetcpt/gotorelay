package queue

import (
	"sync"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestPushDoesNotRaceWithCloseInput(t *testing.T) {
	q := New(10)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = q.Push(tasks.Task{})
			}
		}()
	}
	time.Sleep(5 * time.Millisecond)
	q.CloseInput()
	wg.Wait()
}

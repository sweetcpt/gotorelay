package queue

import (
	"errors"
	"sync"

	"gotobot/internal/scheduler/tasks"
)

var (
	ErrQueueFull   = errors.New("queue full")
	ErrQueueClosed = errors.New("queue closed")
)

type Queue struct {
	ch     chan tasks.Task
	mu     sync.RWMutex
	closed bool
}

func New(capacity int) *Queue {
	return &Queue{ch: make(chan tasks.Task, capacity)}
}

func (q *Queue) Push(task tasks.Task) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrQueueClosed
	}
	select {
	case q.ch <- task:
		return nil
	default:
		return ErrQueueFull
	}
}

func (q *Queue) Pop() <-chan tasks.Task {
	return q.ch
}

func (q *Queue) CloseInput() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	close(q.ch)
}

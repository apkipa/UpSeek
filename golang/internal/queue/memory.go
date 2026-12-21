package queue

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// MemoryTransport implements Publisher and in-memory consumer channels for
// single-process development (dispatch.in_process=true) and unit tests, so
// Master and stateless Workers run the exact same message-passing code path.
type MemoryTransport struct {
	work   map[string]chan WorkMessage
	events chan EventMessage
	done   chan DoneMessage

	mu     sync.Mutex
	closed bool
}

func NewMemoryTransport(bufSize int) *MemoryTransport {
	if bufSize <= 0 {
		bufSize = 256
	}
	return &MemoryTransport{
		work: map[string]chan WorkMessage{
			"FETCH":   make(chan WorkMessage, bufSize),
			"DEMUX":   make(chan WorkMessage, bufSize),
			"ASR":     make(chan WorkMessage, bufSize),
			"SPRITE":  make(chan WorkMessage, bufSize),
			"VISUAL":  make(chan WorkMessage, bufSize),
			"SUMMARY": make(chan WorkMessage, bufSize),
		},
		events: make(chan EventMessage, bufSize*2),
		done:   make(chan DoneMessage, bufSize),
	}
}

func (m *MemoryTransport) WorkChan(taskType string) <-chan WorkMessage {
	return m.work[taskType]
}

func (m *MemoryTransport) EventChan() <-chan EventMessage { return m.events }
func (m *MemoryTransport) DoneChan() <-chan DoneMessage   { return m.done }

func (m *MemoryTransport) PublishWork(ctx context.Context, msg WorkMessage) error {
	ch, ok := m.work[msg.TaskType]
	if !ok {
		return fmt.Errorf("memory transport: unknown task_type %q", msg.TaskType)
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return fmt.Errorf("memory transport closed")
	}
	select {
	case ch <- msg:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RequeueWorkAfter schedules msg back onto its in-process stage channel after
// delay, mirroring RocketMQ POP ChangeInvisibleDuration backoff for local
// in-process mode (dispatch.in_process=true).
func (m *MemoryTransport) RequeueWorkAfter(ctx context.Context, msg WorkMessage, delay time.Duration) error {
	if delay <= 0 {
		return m.PublishWork(ctx, msg)
	}
	if _, ok := m.work[msg.TaskType]; !ok {
		return fmt.Errorf("memory transport: unknown task_type %q", msg.TaskType)
	}
	time.AfterFunc(delay, func() {
		tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.PublishWork(tctx, msg)
	})
	return nil
}

func (m *MemoryTransport) PublishEvent(ctx context.Context, msg EventMessage) error {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil
	}
	select {
	case m.events <- msg:
		return nil
	default:
		// Best-effort live event buffer: never stall a worker on UI progress spam.
		return nil
	}
}

func (m *MemoryTransport) PublishDone(ctx context.Context, msg DoneMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return fmt.Errorf("memory transport closed")
	}
	select {
	case m.done <- msg:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *MemoryTransport) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}

package ratelimit

import (
	"context"
	"sync"
	"time"
)

type memoryWindow struct {
	hits   int
	opened time.Time
	length time.Duration
}

func (w *memoryWindow) expired(now time.Time) bool { return !now.Before(w.opened.Add(w.length)) }

// Memory counts inside one process: for tests, and for a deployment that is one process.
// Production wiring uses Postgres so replicas share their budgets.
type Memory struct {
	mu      sync.Mutex
	windows map[string]*memoryWindow
	now     func() time.Time
}

// NewMemory returns an empty in-process counter.
func NewMemory() *Memory { return NewMemoryWithClock(time.Now) }

// NewMemoryWithClock lets a test move time by hand.
func NewMemoryWithClock(now func() time.Time) *Memory {
	return &Memory{windows: map[string]*memoryWindow{}, now: now}
}

// Take implements Counter.
func (m *Memory) Take(_ context.Context, key string, limit int, window time.Duration) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	w, ok := m.windows[key]
	if !ok || w.expired(now) {
		w = &memoryWindow{opened: now, length: window}
		m.windows[key] = w
	}
	if w.hits >= limit {
		return Result{Hits: w.hits, WindowStart: w.opened}, nil
	}
	w.hits++
	return Result{Allowed: true, Hits: w.hits, WindowStart: w.opened}, nil
}

// Peek implements Counter.
func (m *Memory) Peek(_ context.Context, key string, limit int, _ time.Duration) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.windows[key]
	if !ok || w.expired(m.now()) {
		return Result{Allowed: true}, nil
	}
	return Result{Allowed: w.hits < limit, Hits: w.hits, WindowStart: w.opened}, nil
}

// Refund implements Counter.
func (m *Memory) Refund(_ context.Context, key string, windowStart time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w, ok := m.windows[key]; ok && w.hits > 0 && w.opened.Equal(windowStart) && !w.expired(m.now()) {
		w.hits--
	}
	return nil
}

// Clear implements Counter.
func (m *Memory) Clear(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		delete(m.windows, key)
	}
	return nil
}

// Sweep drops windows that have ended and says how many.
func (m *Memory) Sweep(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var removed int64
	for key, w := range m.windows {
		if w.expired(now) {
			delete(m.windows, key)
			removed++
		}
	}
	return removed, nil
}

package ratelimit

import (
	"context"
	"testing"
	"time"
)

type silentCounter struct {
	Counter
	release chan struct{}
}

func (s silentCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	return s.Take(ctx, key, limit, window)
}

func (s silentCounter) Take(context.Context, string, int, time.Duration) (Result, error) {
	<-s.release
	return Result{}, nil
}

// EXC-1368: a request waits on this count, so a database that hangs refuses it.
func TestLimiter_ACounterNobodyAnswersIsAnError(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	limiter := NewLimiter(silentCounter{release: release}, "scope", 1, time.Minute)
	answered := make(chan error, 1)
	go func() {
		_, err := limiter.Allow(context.Background(), "key")
		answered <- err
	}()
	select {
	case err := <-answered:
		if err == nil {
			t.Fatal("got no error")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("no answer")
	}
}

// The same for reading a count, which every sign-in waits on.
func TestLimiter_ACountNobodyReadsIsAnError(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	limiter := NewLimiter(silentCounter{release: release}, "scope", 1, time.Minute)
	answered := make(chan error, 1)
	go func() {
		_, err := limiter.Peek(context.Background(), "key")
		answered <- err
	}()
	select {
	case err := <-answered:
		if err == nil {
			t.Fatal("got no error")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("no answer")
	}
}

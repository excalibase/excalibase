package sshtunnel

import (
	"context"
	"sync"
	"testing"
	"time"
)

type countingPurger struct {
	mu    sync.Mutex
	calls int
	keep  Retention
}

func (p *countingPurger) Purge(_ context.Context, _ time.Time, keep Retention) (Purged, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.keep = keep
	return Purged{Lost: 1}, nil
}

func (p *countingPurger) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestSweeper_PurgesAtOnceAndThenOnEveryTickUntilStopped(t *testing.T) {
	purger := &countingPurger{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewSweeper(purger, 5*time.Millisecond, DefaultRetention()).Run(ctx)
		close(done)
	}()
	waitFor(t, func() bool { return purger.count() >= 3 })
	cancel()
	<-done
	if purger.keep != DefaultRetention() {
		t.Fatalf("kept %+v", purger.keep)
	}
}

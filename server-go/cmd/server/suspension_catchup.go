package main

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/nats-io/nats.go"
)

// suspensionCatchUpWindow is how far back a connection re-announces: as long as
// the engine and auth keep a project they have cached.
const suspensionCatchUpWindow = time.Hour

// suspensionCatchUpTimeout bounds one catch-up pass.
const suspensionCatchUpTimeout = 5 * time.Minute

type recentAnnouncer interface {
	AnnounceRecent(ctx context.Context, window time.Duration) error
}

// suspensionCatchUp re-announces the last hour of suspensions and unsuspends
// each time the bus connects or reconnects (EXC-845). An event published while a
// subscriber was off the bus is gone, and this is what delivers it again.
type suspensionCatchUp struct {
	source recentAnnouncer
	// pauses replays the projects paused within the window (EXC-293); wired once the pause service exists.
	pauses atomic.Pointer[recentAnnouncer]

	wired     chan struct{}
	wiredOnce sync.Once
	stopped   chan struct{}
	stopOnce  sync.Once
	pass      sync.Mutex
}

func newSuspensionCatchUp(source recentAnnouncer) *suspensionCatchUp {
	return &suspensionCatchUp{source: source, wired: make(chan struct{}), stopped: make(chan struct{})}
}

// options makes a connection run the catch-up. The pass runs off the bus's
// callback goroutine, once the announcer is wired (ready).
func (c *suspensionCatchUp) options(opts []nats.Option) []nats.Option {
	return natsauth.OnConnected(opts, func() { go c.run() })
}

// ready lets the passes start: the announcer they use is wired.
func (c *suspensionCatchUp) ready() { c.wiredOnce.Do(func() { close(c.wired) }) }

// replayAlso adds a second source to every pass.
func (c *suspensionCatchUp) replayAlso(source recentAnnouncer) { c.pauses.Store(&source) }

func (c *suspensionCatchUp) stop() { c.stopOnce.Do(func() { close(c.stopped) }) }

func (c *suspensionCatchUp) run() {
	select {
	case <-c.wired:
	case <-c.stopped:
		return
	}
	select {
	case <-c.stopped:
		return
	default:
	}
	c.pass.Lock()
	defer c.pass.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), suspensionCatchUpTimeout)
	defer cancel()
	go func() {
		select {
		case <-c.stopped:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := c.source.AnnounceRecent(ctx, suspensionCatchUpWindow); err != nil {
		log.Printf("ERROR: suspension catch-up: %v", err)
	}
	if pauses := c.pauses.Load(); pauses != nil {
		if err := (*pauses).AnnounceRecent(ctx, suspensionCatchUpWindow); err != nil {
			log.Printf("ERROR: pause catch-up: %v", err)
		}
	}
}

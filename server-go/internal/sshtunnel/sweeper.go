package sshtunnel

import (
	"context"
	"log"
	"time"
)

// DefaultSweepInterval is how often old rows are purged and lost sessions closed.
const DefaultSweepInterval = time.Minute

// Purger is what the sweeper runs.
type Purger interface {
	Purge(ctx context.Context, now time.Time, keep Retention) (Purged, error)
}

// Sweeper keeps the session and auth event tables to their retention.
type Sweeper struct {
	purger   Purger
	interval time.Duration
	keep     Retention
	now      func() time.Time
}

// NewSweeper purges through purger every interval.
func NewSweeper(purger Purger, interval time.Duration, keep Retention) *Sweeper {
	return &Sweeper{purger: purger, interval: interval, keep: keep, now: time.Now}
}

// Run purges at once and then every interval until ctx ends. Every replica may
// run it: each purge only deletes or closes what is past its time.
func (s *Sweeper) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		s.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Sweeper) sweep(ctx context.Context) {
	purged, err := s.purger.Purge(ctx, s.now(), s.keep)
	if err != nil {
		log.Printf("ERROR: ssh tunnel sweep: %v", err)
		return
	}
	if purged.Sessions+purged.Events+purged.Closures+purged.Lost > 0 {
		log.Printf("ssh tunnel sweep: %d sessions, %d auth events and %d pushed closures past retention removed, %d lost sessions closed",
			purged.Sessions, purged.Events, purged.Closures, purged.Lost)
	}
}

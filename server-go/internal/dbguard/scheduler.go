package dbguard

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// Start runs the detector at once and then every interval while this replica
// leads, so one replica reads and bans at a time. It returns its stop.
func Start(ctx context.Context, detector *Detector, leader service.LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			RunIfLeader(ctx, detector, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

// RunIfLeader is one pass on the leading replica. A lease it cannot read is no
// lease; a pass that cannot read its data is logged and acts on nothing.
func RunIfLeader(ctx context.Context, detector *Detector, leader service.LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("automatic ban: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	result, err := detector.Tick(ctx)
	if err != nil {
		log.Printf("automatic ban: no pass, nothing banned: %v", err)
		return
	}
	logResult(result)
}

func logResult(result TickResult) {
	if result.Placed+result.WouldPlace+result.Errors == 0 && !result.BreakerTripped {
		return
	}
	log.Printf("automatic ban: placed %d, would place %d, errors %d, skipped %v, series without a database %d, breaker %t",
		result.Placed, result.WouldPlace, result.Errors, result.Skipped, result.Unattributed, result.BreakerTripped)
}

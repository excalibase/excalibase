package main

import (
	"context"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Blocked addresses (EXC-923) lift on their own: a replica leads the sweep
// that drops lapsed bans and re-renders the Services without them.
const (
	banSweepLockID   int64 = 0x6168_0acb_b4a5_9c13
	banSweepInterval       = time.Minute
)

// bansRoutes mounts the blocked addresses even before their service is wired,
// answering 503 until it is.
func (d *handlerDeps) bansRoutes() func(chi.Router) {
	if d.dbBansHandler == nil {
		return handler.NewDBBansHandler(nil, nil).Routes
	}
	return d.dbBansHandler.Routes
}

// newDBBansHandler starts without its service, which is wired once built.
func newDBBansHandler(sqlStore any) *handler.DBBansHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewDBBansHandler(nil, audit)
}

// banSweeperWanted: the sweep runs whenever the store holds bans, flag or not,
// so a deny list rendered while dbguard was on still clears at expiry after it is turned off.
func banSweeperWanted(sqlStore storage.PlatformStore) bool {
	_, holdsBans := sqlStore.(storage.DBBanStore)
	return sqlStore != nil && holdsBans
}

// startBanSweeper runs the lapsed-ban sweep on the leading replica.
func startBanSweeper(sqlStore storage.PlatformStore, endpoints *service.DBEndpointService) func() {
	if endpoints == nil || !banSweeperWanted(sqlStore) {
		return func() {
			// no store holds bans: nothing to lift
		}
	}
	lock := leaderLock(sqlStore, banSweepLockID)
	leader := service.NewLeadership(lock)
	stopSweep := endpoints.StartBanSweeper(context.Background(), leader, banSweepInterval)
	// Once after boot, so databases opened before DB_EDGE_NODES changed follow it.
	stopResync := endpoints.StartEveryNodeResync(context.Background(), leader, banSweepInterval)
	return func() {
		stopResync()
		stopSweep()
	}
}

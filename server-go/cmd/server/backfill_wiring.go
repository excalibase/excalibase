package main

import (
	"context"
	"database/sql"
	"log"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/backfill"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	backfillsPerProject = 1
	// A job nobody has saved for this long is taken by whichever process looks next.
	backfillStale        = 3 * time.Minute
	backfillRecoverEvery = time.Minute
	backfillLockBackoff  = 2 * time.Second
	backfillMaxBackoff   = time.Minute
)

// newBackfillHandler runs batched backfills (EXC-935) and takes back the
// ones a stopped process left running.
func newBackfillHandler(ctx context.Context, cfg config.AppConfig, schema *handler.SchemaHandler, platformDB *sql.DB) *handler.BackfillHandler {
	jobs := pgstore.NewBackfillJobs(platformDB)
	schema.OfferBackfill(backfillOffered(cfg))
	backfills := handler.NewBackfillHandler(schema, jobs, cfg.ProjectDBLockTimeout)
	manager := backfill.NewManager(ctx, jobs, backfills.Target,
		backfill.Options{LockBackoff: backfillLockBackoff, MaxBackoff: backfillMaxBackoff}, backfillsPerProject)
	manager.SetEnabled(func() bool { return features.Enabled(ctx, cfg.Features(), features.Backfill) })
	backfills.UseManager(manager)
	go func() {
		ticker := time.NewTicker(backfillRecoverEvery)
		defer ticker.Stop()
		for {
			if features.Enabled(ctx, cfg.Features(), features.Backfill) {
				if err := manager.Recover(ctx, backfillStale); err != nil {
					log.Printf("backfill recovery: %v", err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return backfills
}

// mountBackfills registers the backfill routes of a project's schema group.
// Writes sit on the group's Developer rung; the reads show the user's SQL, so
// they take the same rung.
func mountBackfills(r chi.Router, backfills *handler.BackfillHandler, flags features.Flags, store storage.InstanceStore, sqlStore storage.OrgStore) {
	if backfills == nil {
		return
	}
	gate := features.Require(flags, features.Backfill)
	reader := r.With(gate, custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
	reader.Get("/backfills", backfills.List)
	reader.Get("/backfills/{jobId}", backfills.Get)
	writer := r.With(gate, custommw.LimitBody(custommw.SchemaBodyLimit))
	writer.Post("/backfills", backfills.Start)
	writer.Post("/backfills/{jobId}/stop", backfills.Stop)
	writer.Post("/backfills/{jobId}/continue", backfills.Resume)
}

// backfillOffered is whether advice may offer the batched backfill: it is asked each time, so turning the
// feature on or off takes effect without a restart of the offer.
func backfillOffered(cfg config.AppConfig) func() bool {
	return func() bool { return features.Enabled(context.Background(), cfg.Features(), features.Backfill) }
}

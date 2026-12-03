package duework

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Sources are the platform's own records of who has scheduled work. They are
// read from the platform database only: a backfill that opened every tenant
// database would repeat the sweep this table replaces.
type Sources struct {
	// FunctionProjects lists the projects with at least one deployed function.
	FunctionProjects func(ctx context.Context) ([]string, error)
	// Schedules lists the enabled backup schedules.
	Schedules func(ctx context.Context) ([]domain.BackupSchedule, error)
}

// Backfill creates the rows a project should have, leaving existing ones as
// they are, so it is safe on every boot of every replica. A function project's
// rows are due now; the handler removes them when the project turns out to have
// nothing scheduled. A backup row is due at the schedule's next fire.
func Backfill(ctx context.Context, store storage.DueWorkStore, src Sources, now time.Time, logger *log.Logger) error {
	projects, err := src.FunctionProjects(ctx)
	if err != nil {
		return fmt.Errorf("list function projects: %w", err)
	}
	schedules, err := src.Schedules(ctx)
	if err != nil {
		return fmt.Errorf("list backup schedules: %w", err)
	}
	for _, projectID := range projects {
		for _, kind := range []string{storage.DueFunctionTasks, storage.DueFunctionCron} {
			if err := store.SeedDueWork(ctx, kind, projectID, now, now); err != nil {
				return err
			}
		}
	}
	for _, sched := range schedules {
		parsed, err := backupParser.Parse(sched.Cron)
		if err != nil {
			logger.Printf("due work: backup schedule of %s not backfilled: %v", sched.ProjectID, err)
			continue
		}
		if err := store.SeedDueWork(ctx, storage.DueBackup, sched.ProjectID, parsed.Next(now), now); err != nil {
			return err
		}
	}
	return nil
}

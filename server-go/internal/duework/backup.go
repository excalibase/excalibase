package duework

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BackupSchedules reads a project's saved schedule.
type BackupSchedules interface {
	GetSchedule(ctx context.Context, projectID string) (*domain.BackupSchedule, error)
}

// BackupTrigger takes a project's scheduled backup.
type BackupTrigger interface {
	TriggerScheduledBackup(ctx context.Context, projectID string) (map[string]interface{}, error)
}

// BackupConfig wires the backup handler.
type BackupConfig struct {
	Schedules BackupSchedules
	Backups   BackupTrigger
	// Timeout bounds one backup trigger.
	Timeout time.Duration
	Now     func() time.Time
	Logger  *log.Logger
}

// backupParser reads what the schedule routes accept: five fields or a descriptor.
var backupParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

type backupHandler struct{ cfg BackupConfig }

// NewBackupHandler fires a project's scheduled backup. The row is re-armed at
// the schedule's next fire before the backup starts, so a window is backed up at
// most once: a replica that dies mid-backup skips that window instead of
// starting a second backup, and a failing backup is not retried in a loop.
func NewBackupHandler(cfg BackupConfig) Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Minute
	}
	return backupHandler{cfg}
}

func (h backupHandler) Handle(ctx context.Context, work storage.DueWork) Outcome {
	sched, err := h.cfg.Schedules.GetSchedule(ctx, work.ProjectID)
	if err != nil {
		return Outcome{Err: fmt.Errorf("read backup schedule: %w", err)}
	}
	if sched == nil || !sched.Enabled {
		return Outcome{Delete: true}
	}
	parsed, err := backupParser.Parse(sched.Cron)
	if err != nil {
		return Outcome{Err: fmt.Errorf("backup schedule %q: %w", sched.Cron, err)}
	}
	projectID := work.ProjectID
	return Outcome{
		Next: parsed.Next(h.cfg.Now()),
		Then: func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(ctx, h.cfg.Timeout)
			defer cancel()
			if _, err := h.cfg.Backups.TriggerScheduledBackup(ctx, projectID); err != nil {
				h.cfg.Logger.Printf("due work: scheduled backup of %s failed: %v", projectID, err)
			}
		},
	}
}

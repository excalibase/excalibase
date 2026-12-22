package config

import (
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// mysqlBackupSchedules: one full backup a day on every plan, the time Postgres
// uses too (EXC-1084, owner 12-21). MOCO writes the binlogs since the last run
// into each run, and the platform ships the newest binlogs every minute between
// runs (EXC-587), so a restore reaches any time in the kept days, not only a
// backup time.
var mysqlBackupSchedules = map[domain.TierType]string{
	domain.Free:       DefaultBackupSchedule,
	domain.Standard:   DefaultBackupSchedule,
	domain.Enterprise: DefaultBackupSchedule,
}

// MySQLBackupSchedule is the five-field schedule a MySQL project of tier is
// backed up on; a tier without one is refused, never given a default.
func MySQLBackupSchedule(tier domain.TierType) (string, error) {
	schedule, ok := mysqlBackupSchedules[tier]
	if !ok {
		return "", fmt.Errorf("no MySQL backup schedule for tier %s", tier)
	}
	return schedule, nil
}

// backupDay is the period of DefaultBackupSchedule.
const backupDay = 24 * time.Hour

// mysqlBackupIntervals are the schedules' periods: a single host takes MySQL
// backups itself and runs one once the last is this old.
var mysqlBackupIntervals = map[domain.TierType]time.Duration{
	domain.Free:       backupDay,
	domain.Standard:   backupDay,
	domain.Enterprise: backupDay,
}

// MySQLBackupInterval is how often a MySQL project of tier is backed up.
func MySQLBackupInterval(tier domain.TierType) (time.Duration, error) {
	interval, ok := mysqlBackupIntervals[tier]
	if !ok {
		return 0, fmt.Errorf("no MySQL backup interval for tier %s", tier)
	}
	return interval, nil
}

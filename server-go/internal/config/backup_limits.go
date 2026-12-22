package config

import (
	"errors"
	"fmt"
	"math/bits"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/robfig/cron/v3"
)

// ErrBackupRetentionLimit refuses a request to keep backups longer than the plan does.
var ErrBackupRetentionLimit = errors.New("backups are kept for 7 days at most; use a retention of 7 days or fewer")

// ErrBackupFrequencyLimit refuses a request to back up more often than the plan does.
var ErrBackupFrequencyLimit = errors.New("backups run once a day at most; use a schedule such as \"0 2 * * *\"")

// DefaultBackupSchedule is the one daily time every backed-up database runs at, Postgres and MySQL alike
// (EXC-1084): the single source, so the two engines never drift apart.
const DefaultBackupSchedule = "0 2 * * *"

// BackupLimit is what a hosted project may ask of its backups: one full backup a day, kept RetentionDays
// days (EXC-1045, owner 12-21: "should 7 days only"; every plan alike, more is refused for now). Self-hosted
// installs pay for their own storage and are not held to it.
type BackupLimit struct {
	RetentionDays int
	PerDay        int
}

// backupLimits are the numbers, one place. A plan with its own numbers later is a line here.
var backupLimits = map[domain.TierType]BackupLimit{
	domain.Free:       {RetentionDays: 7, PerDay: 1},
	domain.Standard:   {RetentionDays: 7, PerDay: 1},
	domain.Enterprise: {RetentionDays: 7, PerDay: 1},
}

// BackupLimitFor is the limit of tier; a plan without one is refused, never given none.
func BackupLimitFor(tier domain.TierType) (BackupLimit, error) {
	limit, ok := backupLimits[tier]
	if !ok {
		return BackupLimit{}, fmt.Errorf("no backup limit for tier %s", tier)
	}
	return limit, nil
}

// CheckRetention refuses a retention past the limit. 0 is "not said": SettleRetention gives it the limit.
func (l BackupLimit) CheckRetention(days int) error {
	if days > l.RetentionDays {
		return ErrBackupRetentionLimit
	}
	return nil
}

// SettleRetention turns a retention that was not said into the limit: a backup with no retention is kept forever.
func (l BackupLimit) SettleRetention(days int) int {
	if days <= 0 {
		return l.RetentionDays
	}
	return days
}

// backupDayParser reads the five-field crontab; descriptors are read by hand below.
var backupDayParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// CheckSchedule refuses a schedule that fires more than PerDay times on a day. One that is not a schedule at all
// passes: the schedule check that follows refuses it with its own reason.
func (l BackupLimit) CheckSchedule(schedule string) error {
	schedule = strings.TrimSpace(schedule)
	if schedule == "@hourly" {
		return ErrBackupFrequencyLimit
	}
	if len(strings.Fields(schedule)) != 5 {
		return nil
	}
	parsed, err := backupDayParser.Parse(schedule)
	if err != nil {
		return nil
	}
	spec, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return nil
	}
	// Each day fires once per hour-and-minute pair of the fields; day, month and weekday only pick which days.
	if firesPerDay(spec) > l.PerDay {
		return ErrBackupFrequencyLimit
	}
	return nil
}

// starBit marks a field written with a star; it is not one of the field's values.
const starBit = uint64(1) << 63

func firesPerDay(spec *cron.SpecSchedule) int {
	return bits.OnesCount64(spec.Hour&^starBit) * bits.OnesCount64(spec.Minute&^starBit)
}

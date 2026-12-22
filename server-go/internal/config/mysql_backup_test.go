package config

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var mysqlBackupTiers = []domain.TierType{domain.Free, domain.Standard, domain.Enterprise}

// EXC-1084 (owner 12-21, EXC-1045): one full backup a day on every plan, MySQL
// too. The schedule is read as a cron: any two runs are 24 hours apart, so a
// differently written daily schedule would pass and an hourly one never does.
func TestMySQLBackupSchedule_IsOneRunEvery24HoursOnEveryTier(t *testing.T) {
	starts := []time.Time{
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 1, 59, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 13, 30, 0, 0, time.UTC),
	}
	for _, tier := range mysqlBackupTiers {
		schedule, err := MySQLBackupSchedule(tier)
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		parsed, err := backupDayParser.Parse(schedule)
		if err != nil {
			t.Fatalf("%s: %q does not parse: %v", tier, schedule, err)
		}
		for _, start := range starts {
			first := parsed.Next(start)
			second := parsed.Next(first)
			if gap := second.Sub(first); gap != 24*time.Hour {
				t.Errorf("%s %q: runs %s and %s are %s apart, want 24h", tier, schedule, first, second, gap)
			}
		}
		limit, err := BackupLimitFor(tier)
		if err != nil {
			t.Fatal(err)
		}
		if err := limit.CheckSchedule(schedule); err != nil {
			t.Errorf("%s: the plan's own MySQL schedule %q breaks the plan's backup limit: %v", tier, schedule, err)
		}
	}
	if _, err := MySQLBackupSchedule("GOLD"); err == nil {
		t.Error("an unknown tier got a schedule")
	}
}

// One source: MySQL runs at the time Postgres backups default to.
func TestMySQLBackupSchedule_IsThePostgresDefault(t *testing.T) {
	for _, tier := range mysqlBackupTiers {
		if got, _ := MySQLBackupSchedule(tier); got != DefaultBackupSchedule {
			t.Errorf("%s: %q, want the shared default %q", tier, got, DefaultBackupSchedule)
		}
	}
}

func TestMySQLBackupInterval_IsADayOnEveryTier(t *testing.T) {
	for _, tier := range mysqlBackupTiers {
		if got, err := MySQLBackupInterval(tier); err != nil || got != 24*time.Hour {
			t.Errorf("%s: %v %v, want 24h", tier, got, err)
		}
	}
	if _, err := MySQLBackupInterval("GOLD"); err == nil {
		t.Error("a tier without a schedule got an interval")
	}
}

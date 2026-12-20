package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestEveryPlanKeepsBackupsSevenDaysAtMostOncePerDay(t *testing.T) {
	for _, plan := range []domain.TierType{domain.Free, domain.Standard, domain.Enterprise} {
		limit, err := BackupLimitFor(plan)
		if err != nil {
			t.Fatalf("%s: %v", plan, err)
		}
		if limit.RetentionDays != 7 {
			t.Errorf("%s keeps %d days, want 7", plan, limit.RetentionDays)
		}
	}
	if _, err := BackupLimitFor(domain.TierType("nonsense")); err == nil {
		t.Error("a plan with no backup limit must be refused, not given none")
	}
}

func TestBackupLimitRetention(t *testing.T) {
	limit, _ := BackupLimitFor(domain.Standard)
	for days, wantErr := range map[int]bool{1: false, 7: false, 8: true, 30: true, 365: true} {
		err := limit.CheckRetention(days)
		if wantErr != (err != nil) {
			t.Errorf("retention %d: err = %v", days, err)
		}
		if wantErr && !errors.Is(err, ErrBackupRetentionLimit) {
			t.Errorf("retention %d: %v is not ErrBackupRetentionLimit", days, err)
		}
	}
	// 0 means "unset": it is settled to the limit by SettleRetention and is not an error here.
	if err := limit.CheckRetention(0); err != nil {
		t.Errorf("retention 0 is unset, not too long: %v", err)
	}
	if got := limit.SettleRetention(0); got != 7 {
		t.Errorf("SettleRetention(0) = %d, want 7 (never keep forever)", got)
	}
	if got := limit.SettleRetention(3); got != 3 {
		t.Errorf("SettleRetention(3) = %d, want 3", got)
	}
}

func TestBackupLimitSchedule(t *testing.T) {
	limit, _ := BackupLimitFor(domain.Standard)
	allowed := []string{"0 2 * * *", "30 23 * * *", "0 2 * * 1", "0 2 1 * *", "0 2 * * 1-5", "@daily", "@weekly", "@monthly", "15 4 */2 * *"}
	refused := []string{"0 * * * *", "@hourly", "0 */6 * * *", "0 2,14 * * *", "0 2-5 * * *", "*/15 * * * *"}
	for _, schedule := range allowed {
		if err := limit.CheckSchedule(schedule); err != nil {
			t.Errorf("%q must be allowed: %v", schedule, err)
		}
	}
	for _, schedule := range refused {
		err := limit.CheckSchedule(schedule)
		if !errors.Is(err, ErrBackupFrequencyLimit) {
			t.Errorf("%q: err = %v, want ErrBackupFrequencyLimit", schedule, err)
		}
	}
	// A schedule that is not a schedule is the schedule check's to refuse, not this one's.
	for _, schedule := range []string{"", "nonsense", "0 0 2 * * *"} {
		if err := limit.CheckSchedule(schedule); err != nil {
			t.Errorf("%q: %v", schedule, err)
		}
	}
}

func TestBackupLimitMessagesAreForCustomers(t *testing.T) {
	limit, _ := BackupLimitFor(domain.Free)
	for _, err := range []error{limit.CheckRetention(90), limit.CheckSchedule("0 * * * *")} {
		msg := err.Error()
		if !strings.Contains(msg, "7 days") && !strings.Contains(msg, "once a day") {
			t.Errorf("message does not say the limit: %q", msg)
		}
		if len(msg) > 160 || strings.Contains(msg, "config") || strings.Contains(msg, "tier") {
			t.Errorf("message is not short and plain: %q", msg)
		}
	}
}

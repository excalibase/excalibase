package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// storedWindow writes a window straight to the row, as an earlier release could have.
func storedWindow(t *testing.T, svc *ProvisioningService, window string, minutes int) {
	t.Helper()
	inst, err := svc.GetInstance(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	inst.MaintenanceWindow = window
	inst.MaintenanceWindowDurationMinutes = &minutes
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

type fakeHistoryReader struct {
	fakeSkipReader
	runs []domain.MaintenanceUpdate
}

func (f fakeHistoryReader) MaintenanceUpdates(context.Context, string, int) ([]domain.MaintenanceUpdate, error) {
	return f.runs, nil
}

func TestGetMaintenanceWindowNamesNoNextRunForAStoredWindowThatCanNeverRun(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	storedWindow(t, svc, "sunday 02:00", 30)
	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NextRunAt != nil {
		t.Errorf("a 30 minute window never runs but shows a next run: %v", cfg.NextRunAt)
	}
	if !cfg.WindowTooShort {
		t.Error("a 30 minute window was not reported as too short")
	}
}

func TestGetMaintenanceWindowFlagsAShortWindowThatCanStillRunAtItsStart(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	storedWindow(t, svc, "sunday 02:00", MinMaintenanceWindowMinutes-1)
	cfg, _ := svc.GetMaintenanceWindow(testOpsDB)
	if cfg.NextRunAt == nil || !cfg.WindowTooShort {
		t.Errorf("a window just under the minimum: next %v, tooShort %v", cfg.NextRunAt, cfg.WindowTooShort)
	}
	storedWindow(t, svc, "sunday 02:00", MinMaintenanceWindowMinutes)
	if cfg, _ = svc.GetMaintenanceWindow(testOpsDB); cfg.WindowTooShort {
		t.Error("a window of the minimum was flagged too short")
	}
}

// openWindow is a two hour window that opened ten minutes ago.
func openWindow(t *testing.T, svc *ProvisioningService) time.Time {
	t.Helper()
	start := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Minute)
	storedWindow(t, svc, fmt.Sprintf("%s %02d:%02d", strings.ToLower(start.Weekday().String()), start.Hour(), start.Minute()), 120)
	return start
}

func TestGetMaintenanceWindowShowsNextWeekOnceTheOpenWindowWasServed(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	start := openWindow(t, svc)
	cfg, _ := svc.GetMaintenanceWindow(testOpsDB)
	if cfg.NextRunAt == nil || !cfg.NextRunAt.Equal(start) {
		t.Fatalf("an unserved open window: next %v, want %v", cfg.NextRunAt, start)
	}
	svc.SetMaintenanceSkips(fakeHistoryReader{runs: []domain.MaintenanceUpdate{{Window: start, Status: domain.MaintenanceCompleted}}})
	cfg, _ = svc.GetMaintenanceWindow(testOpsDB)
	if want := start.AddDate(0, 0, 7); cfg.NextRunAt == nil || !cfg.NextRunAt.Equal(want) {
		t.Errorf("served window shows next %v, want %v", cfg.NextRunAt, want)
	}
}

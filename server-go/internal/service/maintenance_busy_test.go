package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type latestUpgradeFake struct {
	run *domain.MajorUpgrade
	err error
}

func (f latestUpgradeFake) LatestMajorUpgrade(context.Context, string) (*domain.MajorUpgrade, error) {
	return f.run, f.err
}

func TestMaintenanceBusy_AnUnfinishedMajorUpgradeBlocksTheUpdate(t *testing.T) {
	busy := MaintenanceBusyOnMajorUpgrade(latestUpgradeFake{run: &domain.MajorUpgrade{Status: domain.MajorUpgradeRunning}})
	if reason, err := busy(context.Background(), "p1"); err != nil || reason == "" {
		t.Fatalf("running upgrade: %q, %v", reason, err)
	}
	for _, run := range []*domain.MajorUpgrade{nil, {Status: domain.MajorUpgradeCompleted}, {Status: domain.MajorUpgradeRolledBack}} {
		if reason, err := MaintenanceBusyOnMajorUpgrade(latestUpgradeFake{run: run})(context.Background(), "p1"); err != nil || reason != "" {
			t.Fatalf("run %+v: %q, %v", run, reason, err)
		}
	}
}

func TestMaintenanceBusy_AnErrorReadingTheUpgradeIsAnError(t *testing.T) {
	busy := MaintenanceBusyOnMajorUpgrade(latestUpgradeFake{err: errors.New("db down")})
	if _, err := busy(context.Background(), "p1"); err == nil {
		t.Fatal("an unreadable upgrade state was read as idle")
	}
}

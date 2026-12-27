package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func mysqlSettings(t *testing.T, svc *ProvisioningService, projectID string) *ClusterSettings {
	t.Helper()
	settings, err := svc.ClusterSettings(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

// EXC-1012: the settings of a MySQL database say what is true of it.
func TestMySQLClusterSettings_SayTheMostCopiesAndThatGrowingRestartsThePrimary(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	one := mysqlSettings(t, svc, inst.ProjectID)
	if one.MaxCopies != 3 || !one.GrowRestartsPrimary {
		t.Errorf("one copy on Standard: maxCopies %d, growRestartsPrimary %v; want 3, true", one.MaxCopies, one.GrowRestartsPrimary)
	}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
	if three := mysqlSettings(t, svc, inst.ProjectID); three.GrowRestartsPrimary {
		t.Error("a database that cannot grow further restarts nothing by growing")
	}
}

// A plan change is a restart for the only server there is, and a switch-over with more.
func TestMySQLClusterSettings_SayWhenMovingOntoThePlanRestarts(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	if mysqlSettings(t, svc, inst.ProjectID).PlanChangeRestarts {
		t.Error("on the organization's plan there is nothing to move")
	}
	setOrgTier(svc, "org1", domain.Enterprise)
	if !mysqlSettings(t, svc, inst.ProjectID).PlanChangeRestarts {
		t.Error("one copy moving to another size restarts")
	}
	setOrgTier(svc, "org1", domain.Standard)
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
	setOrgTier(svc, "org1", domain.Enterprise)
	if mysqlSettings(t, svc, inst.ProjectID).PlanChangeRestarts {
		t.Error("three copies switch over instead")
	}
}

// vanishingRow deletes the project while its copies are being recorded.
type vanishingRow struct{ *storage.FileSystemStore }

var errRowGone = errors.New("the row is gone")

func (v vanishingRow) UpdateCopiesIfStatus(id string, _ int, _ string) error {
	if err := v.Delete(id); err != nil {
		return err
	}
	return errRowGone
}

func TestGrowingMySQL_AProjectGoneMeanwhileIsAnErrorNotACrash(t *testing.T) {
	f := newFillingFixture(t)
	f.svc.store = vanishingRow{f.store}
	if err := f.grow(); !errors.Is(err, errRowGone) {
		t.Fatalf("err = %v, want the failed record", err)
	}
}

// The read-only login can be added to a MySQL project too, so the read says so.
func TestMySQLClusterSettings_SayTheReadOnlyLoginCanBeAdded(t *testing.T) {
	svc, _, _, inst := setupMySQLCopiesTest(t)
	svc.SetVault(newFakeVault())
	if !mysqlSettings(t, svc, inst.ProjectID).ReadLoginOffered {
		t.Error("a project with no read-only login filed may be given one")
	}
}

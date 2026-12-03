package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// With copies a database's own choice, a plan's instance count is not what any new database runs, so
// saving the plan asks nothing of the nodes; with it off the plan still must fit them (EXC-901).
func TestPlanEditChecksNoNodesOnlyWhileCopiesAreTheDatabasesOwn(t *testing.T) {
	ctx := context.Background()
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = roomyNodes(1)
	assertTooFewNodes(t, svc.RequireNodesForPlanEdit(ctx, domain.Standard, 3), 3, 1)

	svc.SetFeatures(features.NewStatic(features.DBHA))
	if err := svc.RequireNodesForPlanEdit(ctx, domain.Standard, 3); err != nil {
		t.Errorf("saving a plan of 3 on one node with per-database copies on: %v", err)
	}
}

// The plan budget makes copies the database's own too, but only where it charges.
func TestPlanEditChecksNoNodesWhenThePlanBudgetCharges(t *testing.T) {
	ctx := context.Background()
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = roomyNodes(1)
	svc.flags = features.NewStatic(features.PlanBudget)

	svc.reserver = &recordingReserver{inactive: true}
	assertTooFewNodes(t, svc.RequireNodesForPlanEdit(ctx, domain.Standard, 3), 3, 1)

	svc.reserver = &recordingReserver{}
	if err := svc.RequireNodesForPlanEdit(ctx, domain.Standard, 3); err != nil {
		t.Errorf("saving a plan of 3 on one node with the budget charging: %v", err)
	}
}

// A restore is sized by the copies its source runs, so a one-copy source in a plan of three reserves one volume.
func TestRestoreStorageIsSizedByTheSourcesCopiesWhenCopiesAreTheDatabasesOwn(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := setupProvisioningTest(t)
	plan := config.TierConfig{Instances: 3, MaxCopies: 3}
	one := 1
	source := &domain.DatabaseInstance{ProjectID: "p", Copies: &one}

	got, err := svc.restoreInstances(ctx, source, plan)
	if err != nil || got != 3 {
		t.Fatalf("copies off: %d, %v; want the plan's 3", got, err)
	}
	svc.SetFeatures(features.NewStatic(features.DBHA))
	got, err = svc.restoreInstances(ctx, source, plan)
	if err != nil || got != 1 {
		t.Fatalf("copies on: %d, %v; want the source's 1", got, err)
	}
}

func TestRestoreStorageFollowsTheSourcesCopiesWhenThePlanBudgetCharges(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := setupProvisioningTest(t)
	plan := config.TierConfig{Instances: 3, MaxCopies: 3}
	one := 1
	source := &domain.DatabaseInstance{ProjectID: "p", Copies: &one}
	svc.flags = features.NewStatic(features.PlanBudget)
	svc.reserver = &recordingReserver{}

	if got, err := svc.restoreInstances(ctx, source, plan); err != nil || got != 1 {
		t.Fatalf("budget charging: %d, %v; want the source's 1", got, err)
	}
	svc.reserver = &recordingReserver{inactive: true}
	if got, err := svc.restoreInstances(ctx, source, plan); err != nil || got != 3 {
		t.Fatalf("budget not charging: %d, %v; want the plan's 3", got, err)
	}
}

func TestNotEnoughNodesNamesTheDatabaseNotThePlan(t *testing.T) {
	message := (&NotEnoughNodesError{Tier: domain.Standard, Instances: 3, Nodes: 1}).Error()
	if strings.Contains(message, "plan runs") || !strings.Contains(message, "3 database copies") || !strings.Contains(message, "1 machine") {
		t.Errorf("message %q must speak of the copies asked for and the machines there are", message)
	}
}

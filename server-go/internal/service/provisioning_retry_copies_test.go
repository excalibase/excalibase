package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// threeCopiesOnStandard is what the customer asked for in the retry tests.
func threeCopiesOnStandard(name string) domain.ProvisioningRequest {
	return domain.ProvisioningRequest{ProjectName: name, OrgID: "org1", OwnerID: testUser1,
		DBType: domain.PostgreSQL, PostgresVersion: "17", Copies: copiesOf(3)}
}

// The control: on the same bench the first build of this request runs three copies.
func TestControlTheSameRequestBuildsThreeCopiesAtOnce(t *testing.T) {
	f := newRetryFixture(t)
	setOrgTier(f.svc, "org1", domain.Standard)
	f.mock.Capacity = roomyNodes(3)
	resp, err := f.svc.Provision(context.Background(), threeCopiesOnStandard("first-try"))
	if err != nil || resp.Status != rowActive {
		t.Fatalf("create: %+v %v", resp, err)
	}
	if got := clusterInstances(t, f.mock); got != 3 {
		t.Errorf("the cluster runs %d copies, want 3", got)
	}
}

// "Try again" builds the database the customer asked for, not a smaller one.
func TestARetryKeepsTheChosenCopies(t *testing.T) {
	f := newRetryFixture(t)
	setOrgTier(f.svc, "org1", domain.Standard)
	f.mock.Capacity = roomyNodes(3)
	f.mock.CRDError = errors.New("cluster rejected")
	resp, err := f.svc.Provision(context.Background(), threeCopiesOnStandard("second-try"))
	f.mock.CRDError = nil
	if err != nil || resp.Status != rowFailed {
		t.Fatalf("setup: the create should have failed: %+v %v", resp, err)
	}
	f.projectID = resp.ProjectID
	if row := f.row(t); row.Copies == nil || *row.Copies != 3 {
		t.Fatalf("setup: the failed row records copies %v, want 3", row.Copies)
	}
	if resp, err = f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("setup: the retry did not build: %+v %v", resp, err)
	}
	if got := clusterInstances(t, f.mock); got != 3 {
		t.Errorf("the rebuilt cluster runs %d copies, want the 3 the customer chose", got)
	}
	if row := f.row(t); row.Copies == nil || *row.Copies != 3 {
		t.Errorf("recorded copies %v, want 3", *row.Copies)
	}
}

func TestARetryHoldsTheCopiesToThePlanOfToday(t *testing.T) {
	for name, c := range map[string]struct {
		engine domain.DatabaseType
		tier   domain.TierType
		copies *int
		want   int
	}{
		"kept":                     {domain.PostgreSQL, domain.Standard, copiesOf(2), 2},
		"the plan allows one now":  {domain.PostgreSQL, domain.Free, copiesOf(3), 1},
		"mysql keeps three":        {domain.MySQL, domain.Standard, copiesOf(3), 3},
		"mysql knows no two":       {domain.MySQL, domain.Standard, copiesOf(2), 1},
		"mysql on a one-copy plan": {domain.MySQL, domain.Free, copiesOf(3), 1},
	} {
		svc, _, _ := setupProvisioningTest(t)
		setOrgTier(svc, "org1", c.tier)
		got, err := svc.retryCopies(context.Background(), &domain.DatabaseInstance{OrgID: "org1", DBType: c.engine, Copies: c.copies})
		if err != nil || got == nil || *got != c.want {
			t.Errorf("%s: %v (%v), want %d", name, got, err, c.want)
		}
	}
	svc, _, _ := setupProvisioningTest(t)
	if got, err := svc.retryCopies(context.Background(), &domain.DatabaseInstance{OrgID: "org1"}); got != nil || err != nil {
		t.Errorf("a row with no count: %v %v", got, err)
	}
}

// A retry that finds no room for the copies says so and stays possible: the project is failed as before, the
// copies stay on it, and the next try builds them once there is room.
func TestARetryWithNoRoomForTheCopiesCanBeTriedAgain(t *testing.T) {
	f := newRetryFixture(t)
	setOrgTier(f.svc, "org1", domain.Standard)
	f.change(t, func(row *domain.DatabaseInstance) { row.Tier, row.Copies = domain.Standard, copiesOf(3) })
	f.mock.Capacity = roomyNodes(1)
	if resp, err := f.retry(); err == nil {
		t.Fatalf("three copies on one server: %+v, want a refusal", resp)
	} else {
		t.Logf("the customer reads: %v", err)
	}
	if row := f.row(t); row.CurrentStage != domain.StageFailed || row.Copies == nil || *row.Copies != 3 {
		t.Fatalf("after the refusal: stage %s, copies %v", row.CurrentStage, row.Copies)
	}
	f.mock.Capacity = roomyNodes(3)
	f.now = f.now.Add(RetryCooldown + time.Second)
	if resp, err := f.retry(); err != nil || resp.Status != rowActive || clusterInstances(t, f.mock) != 3 {
		t.Errorf("with room again: %+v %v", resp, err)
	}
}

// Without a readable plan nobody knows how many copies are allowed: the retry is refused, costs no attempt and
// leaves the project as it was.
func TestARetryWithoutAReadablePlanChangesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		breakPlan func(*ProvisioningService)
		want      error
	}{
		"the organization's plan is unknown": {func(s *ProvisioningService) { setOrgTier(s, "org1", domain.TierType("GONE")) }, ErrOrgTierUnresolved},
		"the plans cannot be read":           {func(s *ProvisioningService) { s.SetTierStore(erroringTierStore{}) }, ErrTierConfigUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			setOrgTier(f.svc, "org1", domain.Standard)
			f.change(t, func(row *domain.DatabaseInstance) { row.Tier, row.Copies = domain.Standard, copiesOf(3) })
			c.breakPlan(f.svc)
			before := f.row(t)
			if _, err := f.retry(); !errors.Is(err, c.want) {
				t.Errorf("answered %v, want %v", err, c.want)
			}
			after := f.row(t)
			if after.CurrentStage != domain.StageFailed || after.Copies == nil || *after.Copies != 3 || after.RollbackLog != before.RollbackLog {
				t.Errorf("the project changed: stage %s, copies %v, log %q", after.CurrentStage, after.Copies, after.RollbackLog)
			}
			if got := f.attempts(t); got != 0 {
				t.Errorf("%d attempts counted, want none", got)
			}
		})
	}
}

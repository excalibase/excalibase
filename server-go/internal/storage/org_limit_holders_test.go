package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func holdersFixture() map[string]*domain.DatabaseInstance {
	return map[string]*domain.DatabaseInstance{
		"p1": {ProjectID: "p1", ProjectName: "shop", OrgID: "org1", Status: "ACTIVE"},
		"p2": {ProjectID: "p2", ProjectName: "blog", OrgID: "org1", Status: "PAUSED"},
		"p3": {ProjectID: "p3", ProjectName: "broken", OrgID: "org1", Status: string(domain.StageFailed)},
		"p4": {ProjectID: "p4", ProjectName: "gone", OrgID: "org1", Status: string(domain.StatusPendingDeletion)},
		"p5": {ProjectID: "p5", ProjectName: "theirs", OrgID: "org2", Status: "ACTIVE"},
	}
}

// A failed project is not named and not counted; another org's project is neither.
func TestOrgSlotHolders_AreExactlyWhatTheCountCounts(t *testing.T) {
	instances := holdersFixture()

	holders := OrgSlotHolders(instances, "org1")

	if len(holders) != CountOrgProjectSlots(instances, "org1") {
		t.Fatalf("the list has %d rows but the count says %d", len(holders), CountOrgProjectSlots(instances, "org1"))
	}
	names := map[string]string{}
	for _, h := range holders {
		names[h.Name] = h.Status
	}
	if len(names) != 2 || names["shop"] != "ACTIVE" || names["blog"] != "PAUSED" {
		t.Fatalf("holders = %v, want shop (ACTIVE) and blog (PAUSED) only", names)
	}
}

// The failure this ticket is about: one FAILED project must not keep a Free org out of its only slot,
// while a running, paused or still-building one must.
func TestAdmitOrgProject_FailedDoesNotBlockButLiveStatesDo(t *testing.T) {
	for _, status := range []string{"ACTIVE", "PAUSED", "PAUSING", "RESUMING", domain.StatusProvisioning, string(domain.StatusRestoring)} {
		instances := map[string]*domain.DatabaseInstance{"old": {ProjectID: "old", OrgID: "org1", Status: status}}
		err := AdmitOrgProject(instances, &domain.DatabaseInstance{ProjectID: "new", OrgID: "org1"}, 1)
		if !errors.Is(err, ErrOrgProjectLimitReached) {
			t.Fatalf("%s must hold the only slot, got %v", status, err)
		}
	}
	failed := map[string]*domain.DatabaseInstance{"old": {ProjectID: "old", OrgID: "org1", Status: string(domain.StageFailed)}}
	if err := AdmitOrgProject(failed, &domain.DatabaseInstance{ProjectID: "new", OrgID: "org1"}, 1); err != nil {
		t.Fatalf("a FAILED project must not hold a slot: %v", err)
	}
}

// Retrying a failed project takes a slot back, so it needs a free one.
func TestAdmitOrgProjectUpdate_RetryOfAFailedProjectNeedsAFreeSlot(t *testing.T) {
	instances := map[string]*domain.DatabaseInstance{
		"failed": {ProjectID: "failed", OrgID: "org1", Status: string(domain.StageFailed)},
		"live":   {ProjectID: "live", OrgID: "org1", Status: "ACTIVE"},
	}
	retry := &domain.DatabaseInstance{ProjectID: "failed", OrgID: "org1", Status: domain.StatusProvisioning}

	err := AdmitOrgProjectUpdate(instances, retry, string(domain.StageFailed), 1)
	if !errors.Is(err, ErrOrgProjectLimitReached) {
		t.Fatalf("a retry with no free slot must be refused, got %v", err)
	}
	if err := AdmitOrgProjectUpdate(instances, retry, string(domain.StageFailed), 2); err != nil {
		t.Fatalf("a retry with a free slot must pass: %v", err)
	}
}

// EXC-1267: a project without a database is named without a status, as the database store names it.
func TestOrgSlotHolders_AProjectWithoutADatabaseHasNoStatus(t *testing.T) {
	holders := OrgSlotHolders(map[string]*domain.DatabaseInstance{
		"p": {ProjectID: "p", ProjectName: "shop", OrgID: "org1", Status: "ACTIVE", NoDatabase: true},
		"q": {ProjectID: "q", ProjectName: "web", OrgID: "org1", Status: domain.StatusProvisioning, NoDatabase: true},
	}, "org1")

	if len(holders) != 2 || holders[0] != (SlotHolder{Name: "shop"}) || holders[1].Status != domain.StatusProvisioning {
		t.Fatalf("holders = %+v", holders)
	}
}

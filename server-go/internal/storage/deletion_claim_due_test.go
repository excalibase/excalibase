package storage

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A claim records when the deletion is owed, so the deletion sweep finishes a
// teardown a restart cut short. Without a date nothing but a repeated DELETE
// would ever pick the row up again.
func TestApplyBeginDeletion_RecordsWhenTheDeletionIsOwed(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "proj-due", Status: "ACTIVE"}
	before := time.Now().Add(-time.Second)
	if _, err := ApplyBeginDeletion(inst, nil); err != nil {
		t.Fatal(err)
	}
	if inst.DeletionDueAt == nil || inst.DeletionDueAt.Before(before) || inst.DeletionDueAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("DeletionDueAt = %v, want now", inst.DeletionDueAt)
	}
}

// A project scheduled with a grace period keeps its own date: the claim made
// when that date comes must not move it.
func TestApplyBeginDeletion_KeepsTheScheduledDate(t *testing.T) {
	due := time.Now().Add(-time.Hour).UTC()
	inst := &domain.DatabaseInstance{ProjectID: "proj-due", Status: string(domain.StatusPendingDeletion), DeletionDueAt: &due}
	if _, err := ApplyBeginDeletion(inst, nil); err != nil {
		t.Fatal(err)
	}
	if inst.DeletionDueAt == nil || !inst.DeletionDueAt.Equal(due) {
		t.Fatalf("DeletionDueAt = %v, want the scheduled %v", inst.DeletionDueAt, due)
	}
}

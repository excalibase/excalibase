package domain

import (
	"testing"
	"time"
)

// A customer reads a migration record without the service's own bookkeeping (EXC-1155).
func TestAPublicMigrationRecordLeavesOutTheServicesBookkeeping(t *testing.T) {
	beat := &UTCTime{Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	record := MigrationRecord{ID: "m1", Status: "RUNNING", HeartbeatAt: beat, Replica: "pod-a", Atomic: true}
	got := record.Public()
	if got.HeartbeatAt != nil || got.Replica != "" || got.Atomic || got.ID != "m1" || got.Status != "RUNNING" {
		t.Fatalf("public record %+v", got)
	}
	if record.Replica != "pod-a" {
		t.Fatalf("the stored record was changed: %+v", record)
	}
}

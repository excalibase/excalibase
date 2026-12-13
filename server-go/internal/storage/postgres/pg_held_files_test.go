//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func filesStart(id, container, database string) storage.HeldServiceBackupStart {
	return storage.HeldServiceBackupStart{ID: id, ContainerID: container, ServiceID: database, Kind: "storage", Type: "bucket_files", Location: "files://projects/" + database + "/"}
}

func TestHeldFilesAreRecordedCompletedForTheRetentionPeriodWithANonObjectLocation(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-files", "org-1")
	container := containerIDOf(t, store, "proj-files")
	if err := store.HoldServiceFiles(context.Background(), filesStart("hf-1", container, "proj-files")); err != nil {
		t.Fatal(err)
	}
	got := retainedRowOf(t, store, "hf-1")
	if got.kind != "storage" || got.kindOfBackup != "bucket_files" || got.status != "COMPLETED" || got.location != "files://projects/proj-files/" ||
		got.serviceID != "proj-files" || got.containerID != container || got.orgID != "org-1" {
		t.Fatalf("the record names the database's files: %+v", got)
	}
	if got.untilMinusDeleted != storage.RetainedServiceBackupPeriod {
		t.Fatalf("held for %s, want the backup period %s", got.untilMinusDeleted, storage.RetainedServiceBackupPeriod)
	}
}

func TestHoldingTheFilesTwiceKeepsOneRecord(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-twice", "org-1")
	container := containerIDOf(t, store, "proj-twice")
	for _, id := range []string{"hf-a", "hf-b"} {
		if err := store.HoldServiceFiles(context.Background(), filesStart(id, container, "proj-twice")); err != nil {
			t.Fatal(err)
		}
	}
	if n := syncInt(t, store, `SELECT count(*) FROM retained_service_backups WHERE kind = 'storage' AND service_id = 'proj-twice'`); n != 1 {
		t.Fatalf("a retried removal must not double the record, got %d", n)
	}
}

func TestHeldFilesOfADatabaseInAnotherContainerAreRefused(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-mine", "org-1")
	oldInsert(t, store, "proj-other", "org-2")
	err := store.HoldServiceFiles(context.Background(), filesStart("hf-x", containerIDOf(t, store, "proj-other"), "proj-mine"))
	if !errors.Is(err, storage.ErrHeldBackupServiceGone) {
		t.Fatalf("got %v", err)
	}
	if syncInt(t, store, `SELECT count(*) FROM retained_service_backups`) != 0 {
		t.Fatal("nothing is recorded")
	}
}

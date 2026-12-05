//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func heldBackup(t *testing.T, store *Store, org, id string) string {
	t.Helper()
	container := containerWithServiceRows(t, store, org)
	mustExec(t, store, insertBackupSQL, id, container, "s3://b/"+id)
	if err := deleteWithChoice(t, store, container, storage.KeepBackups); err != nil {
		t.Fatal(err)
	}
	return container
}

func TestAnOrgListsOnlyItsOwnHeldBackups(t *testing.T) {
	store, orgA := zeroStore(t, "ra")
	orgB := creditPerson(t, store, "rb")
	heldBackup(t, store, orgA, "bk-a-1")
	heldBackup(t, store, orgB, "bk-b-1")

	listA, err := store.ListRetainedServiceBackups(context.Background(), orgA)
	if err != nil || len(listA) != 1 || listA[0].ID != "bk-a-1" || listA[0].OrgID != orgA {
		t.Fatalf("org A sees %+v, %v; want only bk-a-1", listA, err)
	}
	listB, err := store.ListRetainedServiceBackups(context.Background(), orgB)
	if err != nil || len(listB) != 1 || listB[0].ID != "bk-b-1" {
		t.Fatalf("org B sees %+v, %v; want only bk-b-1", listB, err)
	}
	if _, err := store.GetRetainedServiceBackup(context.Background(), orgB, "bk-a-1"); !errors.Is(err, storage.ErrRetainedBackupNotFound) {
		t.Fatalf("org B reading org A's backup: %v, want not found", err)
	}
	got, err := store.GetRetainedServiceBackup(context.Background(), orgA, "bk-a-1")
	if err != nil || got.Location != "s3://b/bk-a-1" || got.Kind != "valkey" {
		t.Fatalf("org A reading its own: %+v, %v", got, err)
	}
}

func TestABackupPastItsRetentionIsNotListedOrRead(t *testing.T) {
	store, org := zeroStore(t, "rc")
	heldBackup(t, store, org, "bk-old")
	heldBackup(t, store, org, "bk-new")
	mustExec(t, store, `UPDATE retained_service_backups SET retained_until = now() - interval '1 second' WHERE id = 'bk-old'`)

	list, err := store.ListRetainedServiceBackups(context.Background(), org)
	if err != nil || len(list) != 1 || list[0].ID != "bk-new" {
		t.Fatalf("list = %+v, %v; want only bk-new", list, err)
	}
	if _, err := store.GetRetainedServiceBackup(context.Background(), org, "bk-old"); !errors.Is(err, storage.ErrRetainedBackupNotFound) {
		t.Fatalf("an expired backup: %v, want not found", err)
	}
}

func TestADeletedBackupsRecordIsNotHeld(t *testing.T) {
	store, org := zeroStore(t, "rd")
	container := containerWithServiceRows(t, store, org)
	mustExec(t, store, insertBackupSQL, "bk-gone", container, "s3://b/gone")
	if err := deleteWithChoice(t, store, container, storage.DeleteBackups); err != nil {
		t.Fatal(err)
	}
	if list, err := store.ListRetainedServiceBackups(context.Background(), org); err != nil || len(list) != 0 {
		t.Fatalf("a delete-backups record is due at once and not held: %+v, %v", list, err)
	}
}

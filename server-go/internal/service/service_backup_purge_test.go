package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeRetainedStore struct {
	rows      []storage.RetainedServiceBackup
	removed   []string
	failList  error
	failDrop  map[string]error
	listedAt  time.Time
	listLimit int
}

func (f *fakeRetainedStore) DueRetainedServiceBackups(_ context.Context, now time.Time, limit int) ([]storage.RetainedServiceBackup, error) {
	f.listedAt, f.listLimit = now, limit
	return f.rows, f.failList
}

func (f *fakeRetainedStore) DeleteRetainedServiceBackup(_ context.Context, id string) error {
	if err := f.failDrop[id]; err != nil {
		return err
	}
	f.removed = append(f.removed, id)
	return nil
}

type fakeRemover struct {
	removed []string
	failOn  map[string]error
}

func (f *fakeRemover) RemoveObject(_ context.Context, location string) error {
	if err := f.failOn[location]; err != nil {
		return err
	}
	f.removed = append(f.removed, location)
	return nil
}

func dueBackup(id, location string) storage.RetainedServiceBackup {
	return storage.RetainedServiceBackup{ID: id, ContainerID: "prj-x", Location: location}
}

func TestPurgeRemovesTheObjectThenTheRecordOfEveryDueBackup(t *testing.T) {
	store := &fakeRetainedStore{rows: []storage.RetainedServiceBackup{dueBackup("b1", "s3://bk/one"), dueBackup("b2", "s3://bk/two")}}
	remover := &fakeRemover{}
	purged, err := NewServiceBackupPurger(store, remover).PurgeDue(context.Background())
	if err != nil || purged != 2 {
		t.Fatalf("purged %d, err %v", purged, err)
	}
	if !slices.Equal(remover.removed, []string{"s3://bk/one", "s3://bk/two"}) || !slices.Equal(store.removed, []string{"b1", "b2"}) {
		t.Fatalf("objects %v, records %v", remover.removed, store.removed)
	}
	if store.listLimit != serviceBackupPurgeBatch || store.listedAt.IsZero() {
		t.Fatalf("it lists due rows in batches as of now: limit %d at %v", store.listLimit, store.listedAt)
	}
}

func TestAFailedObjectRemovalKeepsItsRecordAndTheRestStillGo(t *testing.T) {
	store := &fakeRetainedStore{rows: []storage.RetainedServiceBackup{dueBackup("b1", "s3://bk/one"), dueBackup("b2", "s3://bk/two")}}
	boom := errors.New("provider down")
	remover := &fakeRemover{failOn: map[string]error{"s3://bk/one": boom}}
	purged, err := NewServiceBackupPurger(store, remover).PurgeDue(context.Background())
	if !errors.Is(err, boom) || purged != 1 {
		t.Fatalf("purged %d, err %v: the failure is reported and the other backup still purged", purged, err)
	}
	if !slices.Equal(store.removed, []string{"b2"}) {
		t.Fatalf("the record of the backup whose object stayed must stay: removed %v", store.removed)
	}
}

func TestAFailedRecordDeleteIsReportedAndRetriedNextPass(t *testing.T) {
	boom := errors.New("db down")
	store := &fakeRetainedStore{rows: []storage.RetainedServiceBackup{dueBackup("b1", "s3://bk/one")}, failDrop: map[string]error{"b1": boom}}
	purged, err := NewServiceBackupPurger(store, &fakeRemover{}).PurgeDue(context.Background())
	if !errors.Is(err, boom) || purged != 0 {
		t.Fatalf("purged %d, err %v", purged, err)
	}
}

func TestAFailedListIsAnError(t *testing.T) {
	boom := errors.New("db down")
	if _, err := NewServiceBackupPurger(&fakeRetainedStore{failList: boom}, &fakeRemover{}).PurgeDue(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func locationRemover(deleter *fakeObjectDeleter, creds *domain.S3Credentials) *BackupLocationRemover {
	open := func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return deleter, nil }
	return NewBackupLocationRemover(StaticBackupStorage(creds), open)
}

func TestRemovingALocationDeletesOnlyThatObjectInThePlatformBucket(t *testing.T) {
	deleter := newFakeObjectDeleter("keep/me", "valkey/prj-x/full-1", "valkey/prj-x/full-10")
	remover := locationRemover(deleter, testBackupCreds())
	if err := remover.RemoveObject(context.Background(), "s3://excalibase-backups/valkey/prj-x/full-1"); err != nil {
		t.Fatal(err)
	}
	if got := deleter.remaining(); !slices.Equal(got, []string{"keep/me", "valkey/prj-x/full-10"}) {
		t.Fatalf("remaining %v: one key goes, never a prefix", got)
	}
}

func TestALocationWithNoObjectIsNothingToRemove(t *testing.T) {
	deleter := newFakeObjectDeleter("a")
	if err := locationRemover(deleter, testBackupCreds()).RemoveObject(context.Background(), ""); err != nil || len(deleter.deleteCalls) != 0 {
		t.Fatalf("an empty location removes nothing: %v %v", err, deleter.deleteCalls)
	}
}

func TestALocationOutsideThePlatformBucketIsRefusedNotDeleted(t *testing.T) {
	cases := map[string]string{
		"another bucket":   "s3://someone-elses/valkey/x",
		"not s3":           "https://excalibase-backups/valkey/x",
		"no key":           "s3://excalibase-backups",
		"a directory":      "s3://excalibase-backups/valkey/",
		"parent traversal": "s3://excalibase-backups/valkey/../other",
		"not a url":        "%zz",
	}
	for name, location := range cases {
		t.Run(name, func(t *testing.T) {
			deleter := newFakeObjectDeleter("valkey/x")
			err := locationRemover(deleter, testBackupCreds()).RemoveObject(context.Background(), location)
			if !errors.Is(err, ErrBackupLocationUnsafe) || len(deleter.deleteCalls) != 0 {
				t.Fatalf("err = %v, deletes = %v: an unrecognised location must never be deleted", err, deleter.deleteCalls)
			}
		})
	}
}

func TestRemovingWithNoBackupStoreConfiguredFailsAndDeletesNothing(t *testing.T) {
	deleter := newFakeObjectDeleter("a")
	err := locationRemover(deleter, nil).RemoveObject(context.Background(), "s3://excalibase-backups/a")
	if !errors.Is(err, ErrBackupStorageNotConfigured) {
		t.Fatalf("err = %v", err)
	}
}

type fakeBackupPurger struct{ passes int }

func (f *fakeBackupPurger) PurgeDue(context.Context) (int, error) {
	f.passes++
	return 0, nil
}

func TestTheParityJobPurgesRetainedBackupsOnlyWhenItLeads(t *testing.T) {
	leading, follower := &fakeBackupPurger{}, &fakeBackupPurger{}
	job := NewContainerParityJob(&fakeParity{}, NewAlertingService(t.TempDir()), nil)
	job.SetBackupPurger(leading)
	job.RunOnce(context.Background())
	idle := NewContainerParityJob(&fakeParity{}, NewAlertingService(t.TempDir()), staticLeader(false))
	idle.SetBackupPurger(follower)
	idle.RunOnce(context.Background())
	if leading.passes != 1 || follower.passes != 0 {
		t.Fatalf("leader %d, follower %d", leading.passes, follower.passes)
	}
}

type failingBackupPurger struct{}

func (failingBackupPurger) PurgeDue(context.Context) (int, error) {
	return 0, errors.New("provider down")
}

func TestAFailedPurgeNeverHidesTheParityCheck(t *testing.T) {
	checker := &fakeParity{}
	job := NewContainerParityJob(checker, NewAlertingService(t.TempDir()), nil)
	job.SetBackupPurger(failingBackupPurger{})
	job.RunOnce(context.Background())
	if checker.count() != 1 {
		t.Fatal("the parity check must still run")
	}
}

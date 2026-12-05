package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type failureNote struct {
	id, reason string
	wait       time.Duration
}

type fakeRetainedStore struct {
	rows      []storage.RetainedServiceBackup
	removed   []string
	failList  error
	failDrop  map[string]error
	failures  []failureNote
	listLimit int
	stuck     int
}

func (f *fakeRetainedStore) DueRetainedServiceBackups(_ context.Context, limit int) ([]storage.RetainedServiceBackup, error) {
	f.listLimit = limit
	return f.rows, f.failList
}

func (f *fakeRetainedStore) DeleteRetainedServiceBackup(_ context.Context, id string) error {
	if err := f.failDrop[id]; err != nil {
		return err
	}
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeRetainedStore) RecordRetainedServiceBackupFailure(_ context.Context, id, reason string, wait time.Duration) error {
	f.failures = append(f.failures, failureNote{id, reason, wait})
	return nil
}

func (f *fakeRetainedStore) StuckRetainedServiceBackups(context.Context, int) (int, error) {
	return f.stuck, nil
}

type fakeRemover struct {
	removed []string
	failOn  map[string]error
}

func (f *fakeRemover) RemoveObject(_ context.Context, backup storage.RetainedServiceBackup) error {
	if err := f.failOn[backup.Location]; err != nil {
		return err
	}
	f.removed = append(f.removed, backup.Location)
	return nil
}

func dueBackup(id, location string) storage.RetainedServiceBackup {
	return storage.RetainedServiceBackup{ID: id, ContainerID: "prj-x", Kind: "valkey", Status: "COMPLETED", Location: location}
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
	if store.listLimit != serviceBackupPurgeBatch {
		t.Fatalf("it lists due rows in batches: limit %d", store.listLimit)
	}
}

func TestAFailedObjectRemovalKeepsItsRecordBacksOffAndTheRestStillGo(t *testing.T) {
	first := dueBackup("b1", "s3://bk/one")
	first.Attempts = 2
	store := &fakeRetainedStore{rows: []storage.RetainedServiceBackup{first, dueBackup("b2", "s3://bk/two")}}
	boom := errors.New("provider down")
	remover := &fakeRemover{failOn: map[string]error{"s3://bk/one": boom}}
	purger := NewServiceBackupPurger(store, remover)
	purged, err := purger.PurgeDue(context.Background())
	if !errors.Is(err, boom) || purged != 1 {
		t.Fatalf("purged %d, err %v: the failure is reported and the other backup still purged", purged, err)
	}
	if !slices.Equal(store.removed, []string{"b2"}) {
		t.Fatalf("the record of the backup whose object stayed must stay: removed %v", store.removed)
	}
	if len(store.failures) != 1 || store.failures[0].id != "b1" || store.failures[0].wait != 20*time.Minute {
		t.Fatalf("the failure is recorded with a doubled wait after two earlier attempts: %+v", store.failures)
	}
}

func TestTheBackoffDoublesAndIsCapped(t *testing.T) {
	want := map[int]time.Duration{0: 5 * time.Minute, 1: 10 * time.Minute, 3: 40 * time.Minute, 20: 24 * time.Hour, 1000: 24 * time.Hour}
	for attempts, wait := range want {
		if got := serviceBackupBackoff(attempts); got != wait {
			t.Errorf("after %d attempts the wait is %s, want %s", attempts, got, wait)
		}
	}
}

func TestABackupThatMayStillBeWrittenIsNeverPurged(t *testing.T) {
	running := dueBackup("b1", "s3://bk/one")
	running.Status = "RUNNING"
	store := &fakeRetainedStore{rows: []storage.RetainedServiceBackup{running}}
	remover := &fakeRemover{}
	purged, err := NewServiceBackupPurger(store, remover).PurgeDue(context.Background())
	if !errors.Is(err, ErrBackupNotTerminal) || purged != 0 || len(remover.removed) != 0 || len(store.removed) != 0 {
		t.Fatalf("purged %d, err %v, removed %v %v", purged, err, remover.removed, store.removed)
	}
	if len(store.failures) != 1 {
		t.Fatal("it is held back like any failure, so it raises the stuck alert instead of blocking the batch")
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

func backupAt(location string) storage.RetainedServiceBackup { return dueBackup("b1", location) }

func TestRemovingALocationDeletesOnlyThatObjectInThePlatformBucket(t *testing.T) {
	deleter := newFakeObjectDeleter("keep/me", "valkey/prj-x/full-1", "valkey/prj-x/full-10")
	remover := locationRemover(deleter, testBackupCreds())
	if err := remover.RemoveObject(context.Background(), backupAt("s3://excalibase-backups/valkey/prj-x/full-1")); err != nil {
		t.Fatal(err)
	}
	if got := deleter.remaining(); !slices.Equal(got, []string{"keep/me", "valkey/prj-x/full-10"}) {
		t.Fatalf("remaining %v: one key goes, never a prefix", got)
	}
}

func TestALocationWithNoObjectIsNothingToRemove(t *testing.T) {
	deleter := newFakeObjectDeleter("a")
	if err := locationRemover(deleter, testBackupCreds()).RemoveObject(context.Background(), backupAt("")); err != nil || len(deleter.deleteCalls) != 0 {
		t.Fatalf("an empty location removes nothing: %v %v", err, deleter.deleteCalls)
	}
}

func TestALocationOutsideThePlatformBucketIsRefusedNotDeleted(t *testing.T) {
	cases := map[string]string{
		"another bucket":    "s3://someone-elses/valkey/x",
		"not s3":            "https://excalibase-backups/valkey/x",
		"no key":            "s3://excalibase-backups",
		"a directory":       "s3://excalibase-backups/valkey/",
		"parent traversal":  "s3://excalibase-backups/valkey/../other",
		"not a url":         "%zz",
		"a query":           "s3://excalibase-backups/valkey/prj-x/a?versionId=1",
		"a fragment":        "s3://excalibase-backups/valkey/prj-x/a#x",
		"a user":            "s3://me@excalibase-backups/valkey/prj-x/a",
		"a port":            "s3://excalibase-backups:9000/valkey/prj-x/a",
		"an escaped path":   "s3://excalibase-backups/valkey/prj-x%2Fa",
		"another container": "s3://excalibase-backups/valkey/prj-other/full-1",
		"another kind":      "s3://excalibase-backups/postgres/prj-x/full-1",
		"a barman backup":   "s3://excalibase-backups/prj-other/cloud/base/1",
		"the bare prefix":   "s3://excalibase-backups/valkey/prj-x",
	}
	for name, location := range cases {
		t.Run(name, func(t *testing.T) {
			deleter := newFakeObjectDeleter("valkey/x")
			err := locationRemover(deleter, testBackupCreds()).RemoveObject(context.Background(), backupAt(location))
			if !errors.Is(err, ErrBackupLocationUnsafe) || len(deleter.deleteCalls) != 0 {
				t.Fatalf("err = %v, deletes = %v: an unrecognised location must never be deleted", err, deleter.deleteCalls)
			}
		})
	}
}

func TestRemovingWithNoBackupStoreConfiguredFailsAndDeletesNothing(t *testing.T) {
	deleter := newFakeObjectDeleter("a")
	err := locationRemover(deleter, nil).RemoveObject(context.Background(), backupAt("s3://excalibase-backups/a"))
	if !errors.Is(err, ErrBackupStorageNotConfigured) {
		t.Fatalf("err = %v", err)
	}
}

type fakeBackupPurger struct{ passes, stuck int }

func (f *fakeBackupPurger) PurgeDue(context.Context) (int, error) {
	f.passes++
	return 0, nil
}

func (f *fakeBackupPurger) Stuck(context.Context) (int, error) { return f.stuck, nil }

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

func (failingBackupPurger) Stuck(context.Context) (int, error) { return 0, nil }

func openPurgeAlerts(alerts *AlertingService) []domain.Alert {
	var open []domain.Alert
	for _, alert := range alerts.GetActiveAlerts() {
		if alert.Metric == RetainedBackupPurgeMetric {
			open = append(open, alert)
		}
	}
	return open
}

func TestAnAlertStaysOpenWhileRetainedBackupsKeepFailingAndResolvesWhenTheyStop(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	purger := &fakeBackupPurger{stuck: 2}
	job := NewContainerParityJob(&fakeParity{}, alerts, nil)
	job.SetBackupPurger(purger)
	job.RunOnce(context.Background())
	job.RunOnce(context.Background())
	if len(openPurgeAlerts(alerts)) != 1 {
		t.Fatalf("one open alert while rows are stuck, got %d", len(openPurgeAlerts(alerts)))
	}
	purger.stuck = 0
	job.RunOnce(context.Background())
	if len(openPurgeAlerts(alerts)) != 0 {
		t.Fatal("the alert resolves once nothing is stuck")
	}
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

func TestABackupWithAnUnsafeKindOrContainerIdRemovesNothing(t *testing.T) {
	cases := map[string]storage.RetainedServiceBackup{
		"an empty kind":            {Kind: "", ContainerID: "prj-x", Location: "s3://excalibase-backups//prj-x/a"},
		"an empty container":       {Kind: "valkey", ContainerID: "", Location: "s3://excalibase-backups/valkey//a"},
		"a container with ..":      {Kind: "valkey", ContainerID: "../prj-other", Location: "s3://excalibase-backups/valkey/prj-x/a"},
		"a kind with a slash":      {Kind: "valkey/prj-other", ContainerID: "x", Location: "s3://excalibase-backups/valkey/prj-other/x/a"},
		"a container with a slash": {Kind: "valkey", ContainerID: "a/b", Location: "s3://excalibase-backups/valkey/a/b/c"},
		"a backslash":              {Kind: "valkey", ContainerID: `a\b`, Location: "s3://excalibase-backups/valkey/prj-x/a"},
	}
	for name, backup := range cases {
		t.Run(name, func(t *testing.T) {
			deleter := newFakeObjectDeleter("a")
			err := locationRemover(deleter, testBackupCreds()).RemoveObject(context.Background(), backup)
			if !errors.Is(err, ErrBackupLocationUnsafe) || len(deleter.deleteCalls) != 0 {
				t.Fatalf("err = %v, deletes = %v", err, deleter.deleteCalls)
			}
			if !strings.Contains(err.Error(), "own prefix") {
				t.Fatalf("the case must reach the id check, not be refused earlier as a bad location: %v", err)
			}
		})
	}
}

func TestOwnKeyRefusesAnyKindOrContainerThatIsNotOneCleanSegment(t *testing.T) {
	cases := map[string]struct {
		kind, container, key string
		want                 bool
	}{
		"its own prefix":           {"valkey", "prj-x", "valkey/prj-x/a", true},
		"another container":        {"valkey", "prj-x", "valkey/prj-y/a", false},
		"an empty kind":            {"", "prj-x", "/prj-x/a", false},
		"an empty container":       {"valkey", "", "valkey//a", false},
		"a slash in the kind":      {"valkey/prj-x", "y", "valkey/prj-x/y/a", false},
		"a slash in the container": {"valkey", "a/b", "valkey/a/b/c", false},
		"dots in the container":    {"valkey", "..", "valkey/../a", false},
		"dots inside the kind":     {"va..lkey", "prj-x", "va..lkey/prj-x/a", false},
		"a backslash in the kind":  {`val\key`, "prj-x", `val\key/prj-x/a`, false},
		"a backslash in the id":    {"valkey", `a\b`, `valkey/a\b/c`, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := ownKey(storage.RetainedServiceBackup{Kind: c.kind, ContainerID: c.container}, c.key)
			if got != c.want {
				t.Fatalf("ownKey(%q, %q, %q) = %v, want %v", c.kind, c.container, c.key, got, c.want)
			}
		})
	}
}

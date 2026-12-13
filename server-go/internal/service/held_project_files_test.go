package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-944: a database removed with its backups kept keeps its stored files for the same hold, and the retained purge
// clears them when the hold ends.

type fakeFilesRecords struct {
	started []storage.HeldServiceBackupStart
	err     error
}

func (f *fakeFilesRecords) HoldServiceFiles(_ context.Context, start storage.HeldServiceBackupStart) error {
	if f.err != nil {
		return f.err
	}
	f.started = append(f.started, start)
	return nil
}

// fakePublicPurger records the databases whose public buckets were purged, and the order against the hold record.
type fakePublicPurger struct {
	calls   []string
	err     error
	records *fakeFilesRecords
	// recordsAtPurge is how many hold records existed when the purge ran: the purge must come first.
	recordsAtPurge int
}

func (f *fakePublicPurger) PurgePublicBucketObjects(_ context.Context, projectID string) (int, error) {
	f.calls = append(f.calls, projectID)
	if f.records != nil {
		f.recordsAtPurge = len(f.records.started)
	}
	return 0, f.err
}

func newHeldFiles(on bool, container string, records *fakeFilesRecords) *HeldProjectFiles {
	return newHeldFilesWith(on, container, records, &fakePublicPurger{records: records})
}

func newHeldFilesWith(on bool, container string, records *fakeFilesRecords, public projectPublicFilesPurger) *HeldProjectFiles {
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.HeldBackupWriter)
	}
	return NewHeldProjectFiles(records, fakeHomes{container: container}, flags, public)
}

func TestHoldingFilesRecordsThemUnderTheContainerAsFilesOfTheDatabase(t *testing.T) {
	records := &fakeFilesRecords{}
	held, err := newHeldFiles(true, heldTestContainer, records).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err != nil || !held {
		t.Fatalf("held=%v err=%v", held, err)
	}
	if len(records.started) != 1 {
		t.Fatalf("one record, got %d", len(records.started))
	}
	got := records.started[0]
	if got.Kind != HeldBackupKindFiles || got.Type != HeldBackupTypeFiles || got.ContainerID != heldTestContainer ||
		got.ServiceID != heldTestDatabase || got.Location != "files://projects/"+heldTestDatabase+"/" || got.ID == "" {
		t.Fatalf("the record names the database's files: %+v", got)
	}
}

func TestNothingIsHeldWithTheFlagOff(t *testing.T) {
	records := &fakeFilesRecords{}
	held, err := newHeldFiles(false, heldTestContainer, records).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err != nil || held || len(records.started) != 0 {
		t.Fatalf("flag off holds nothing: held=%v err=%v records=%d", held, err, len(records.started))
	}
}

func TestNothingIsHeldForADatabaseOutsideAnyContainer(t *testing.T) {
	records := &fakeFilesRecords{}
	held, err := newHeldFiles(true, "", records).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err != nil || held || len(records.started) != 0 {
		t.Fatalf("no container, no hold: held=%v err=%v", held, err)
	}
}

func TestADatabaseThatLeftTheContainerHoldsNothing(t *testing.T) {
	records := &fakeFilesRecords{err: storage.ErrHeldBackupServiceGone}
	held, err := newHeldFiles(true, heldTestContainer, records).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err != nil || held {
		t.Fatalf("a gone database is purged as today: held=%v err=%v", held, err)
	}
}

func TestAnUnwritableHoldRecordStopsTheStepSoTheFilesAreNotDropped(t *testing.T) {
	records := &fakeFilesRecords{err: errors.New("db down")}
	held, err := newHeldFiles(true, heldTestContainer, records).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err == nil || held {
		t.Fatalf("a record that cannot be written is an error: held=%v err=%v", held, err)
	}
}

// The teardown step.

type fakeFilesHolder struct {
	held bool
	err  error
	seen []string
}

func (f *fakeFilesHolder) Hold(_ context.Context, inst *domain.DatabaseInstance) (bool, error) {
	f.seen = append(f.seen, inst.ProjectID)
	return f.held, f.err
}

func TestARemovalThatKeepsBackupsKeepsTheFilesWhenTheyAreHeld(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	purger, holder := &fakeObjectPurger{}, &fakeFilesHolder{held: true}
	svc.SetObjectPurger(purger)
	svc.SetHeldFiles(holder)
	if err := svc.Deprovision(context.Background(), testDeletingProj); err != nil {
		t.Fatal(err)
	}
	if len(holder.seen) != 1 || len(purger.purgedProjects()) != 0 {
		t.Fatalf("held and not purged: held=%v purged=%v", holder.seen, purger.purgedProjects())
	}
}

func TestARemovalPurgesTheFilesWhenNothingWasHeld(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	purger := &fakeObjectPurger{}
	svc.SetObjectPurger(purger)
	svc.SetHeldFiles(&fakeFilesHolder{held: false})
	if err := svc.Deprovision(context.Background(), testDeletingProj); err != nil {
		t.Fatal(err)
	}
	if len(purger.purgedProjects()) != 1 {
		t.Fatal("nothing held means purged at removal, as today")
	}
}

func TestARemovalThatDeletesBackupsNeverHoldsTheFiles(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	purger, holder := &fakeObjectPurger{}, &fakeFilesHolder{held: true}
	svc.SetObjectPurger(purger)
	svc.SetHeldFiles(holder)
	for _, step := range svc.deletionSteps(true) {
		if step.name != domain.DeletionStepDeleteObjects {
			continue
		}
		if err := step.run(context.Background(), &domain.DatabaseInstance{ProjectID: testDeletingProj}); err != nil {
			t.Fatal(err)
		}
	}
	if len(holder.seen) != 0 || len(purger.purgedProjects()) != 1 {
		t.Fatalf("deleting backups purges the files at removal: held=%v purged=%v", holder.seen, purger.purgedProjects())
	}
}

func TestAFailedHoldKeepsTheProjectDeletingAndDoesNotPurge(t *testing.T) {
	svc, store, _ := setupDeletionTest(t)
	purger := &fakeObjectPurger{}
	svc.SetObjectPurger(purger)
	svc.SetHeldFiles(&fakeFilesHolder{err: errors.New("db down")})
	if err := svc.Deprovision(context.Background(), testDeletingProj); err == nil {
		t.Fatal(testWantErrNil)
	}
	requireDeletingRow(t, store, domain.DeletionStepDeleteObjects)
	if len(purger.purgedProjects()) != 0 {
		t.Fatal("a hold that failed must not fall back to purging")
	}
}

// The purge side: a due record of the files purges the database's prefix; any other record goes to the backup remover.

type fakeBackupRemover struct {
	removed []storage.RetainedServiceBackup
}

func (f *fakeBackupRemover) RemoveObject(_ context.Context, b storage.RetainedServiceBackup) error {
	f.removed = append(f.removed, b)
	return nil
}

func TestADueFilesRecordPurgesTheDatabasesPrefixAndNothingElse(t *testing.T) {
	purger, next := &fakeObjectPurger{}, &fakeBackupRemover{}
	remover := NewHeldFilesRemover(purger, next)
	err := remover.RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindFiles, ServiceID: heldTestDatabase})
	if err != nil {
		t.Fatal(err)
	}
	if got := purger.purgedProjects(); len(got) != 1 || got[0] != heldTestDatabase || len(next.removed) != 0 {
		t.Fatalf("purged %v, backup remover saw %d", got, len(next.removed))
	}
}

func TestADueBackupRecordGoesToTheBackupRemover(t *testing.T) {
	purger, next := &fakeObjectPurger{}, &fakeBackupRemover{}
	err := NewHeldFilesRemover(purger, next).RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindDatabase, ServiceID: heldTestDatabase})
	if err != nil || len(next.removed) != 1 || len(purger.purgedProjects()) != 0 {
		t.Fatalf("err=%v removed=%d purged=%v", err, len(next.removed), purger.purgedProjects())
	}
}

func TestAFilesPurgeThatFailsKeepsTheRecordForARetry(t *testing.T) {
	purger := &fakeObjectPurger{err: errors.New("store down")}
	err := NewHeldFilesRemover(purger, &fakeBackupRemover{}).RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindFiles, ServiceID: heldTestDatabase})
	if err == nil {
		t.Fatal("the purge error reaches the retained purge, which backs off and keeps the record")
	}
}

func TestAFilesRecordWithoutADatabaseIdPurgesNothing(t *testing.T) {
	purger := &fakeObjectPurger{}
	err := NewHeldFilesRemover(purger, &fakeBackupRemover{}).RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindFiles})
	if err == nil || len(purger.purgedProjects()) != 0 {
		t.Fatalf("refused, never a purge of an empty id: %v", err)
	}
}

// Finding 2: the record's location is never empty, so a binary that does not know the kind refuses it instead of
// treating "no location" as "nothing to delete".
func TestTheFilesRecordLocationIsASentinelTheBackupRemoverRefuses(t *testing.T) {
	_, _, err := splitBackupLocation(heldFilesLocation(heldTestDatabase))
	if err == nil || !errors.Is(err, ErrBackupLocationUnsafe) {
		t.Fatalf("an older remover must refuse the files location, got %v", err)
	}
}

// Finding 1: the public buckets' files go at removal, before anything is recorded as held.
func TestHoldingPurgesThePublicBucketsFirstAndRecordsAfter(t *testing.T) {
	records := &fakeFilesRecords{}
	public := &fakePublicPurger{records: records}
	held, err := newHeldFilesWith(true, heldTestContainer, records, public).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err != nil || !held {
		t.Fatalf("held=%v err=%v", held, err)
	}
	if len(public.calls) != 1 || public.calls[0] != heldTestDatabase || public.recordsAtPurge != 0 || len(records.started) != 1 {
		t.Fatalf("public purge %v before the record (records then: %d)", public.calls, public.recordsAtPurge)
	}
}

func TestAPublicPurgeThatFailsHoldsNothingAndStopsTheStep(t *testing.T) {
	records := &fakeFilesRecords{}
	public := &fakePublicPurger{err: errors.New("store down"), records: records}
	held, err := newHeldFilesWith(true, heldTestContainer, records, public).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err == nil || held || len(records.started) != 0 {
		t.Fatalf("a failed purge is an error and records nothing: held=%v err=%v records=%d", held, err, len(records.started))
	}
}

func TestHoldingWithoutFileStorageIsAnErrorNotAHold(t *testing.T) {
	records := &fakeFilesRecords{}
	held, err := newHeldFilesWith(true, heldTestContainer, records, nil).Hold(context.Background(), heldTestInstance(domain.ModeK8s))
	if err == nil || held || len(records.started) != 0 {
		t.Fatalf("no file storage: held=%v err=%v", held, err)
	}
}

func TestADueFilesRecordWithNoFileStorageIsRefusedAndNeverPassedOn(t *testing.T) {
	next := &fakeBackupRemover{}
	err := NewHeldFilesRemover(nil, next).RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindFiles, ServiceID: heldTestDatabase})
	if !errors.Is(err, errHeldFilesNotWired) || len(next.removed) != 0 {
		t.Fatalf("the row stays for a server with file storage: err=%v passed on=%d", err, len(next.removed))
	}
	if err := NewHeldFilesRemover(nil, next).RemoveObject(context.Background(), storage.RetainedServiceBackup{Kind: HeldBackupKindDatabase}); err != nil || len(next.removed) != 1 {
		t.Fatalf("a backup record is unaffected: %v", err)
	}
}

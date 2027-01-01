package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// recordKeeper notes what the project still has at the moment its record is removed.
type recordKeeper struct {
	*storage.FileSystemStore
	left func() []string

	mu      sync.Mutex
	removed int
	found   []string
}

func (r *recordKeeper) Delete(projectID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed++
	r.found = append(r.found, r.left()...)
	return r.FileSystemStore.Delete(projectID)
}

// pausedBucket holds its first listing until it is let go.
type pausedBucket struct {
	*fakeObjectDeleter
	held           atomic.Bool
	entered, leave chan struct{}
}

func (b *pausedBucket) ListKeys(ctx context.Context, bucket, prefix, token string, maxKeys int32) ([]string, string, error) {
	if b.held.CompareAndSwap(false, true) {
		close(b.entered)
		<-b.leave
	}
	return b.fakeObjectDeleter.ListKeys(ctx, bucket, prefix, token, maxKeys)
}

// recordLab is a project with backups, files, apps and a stored password.
type recordLab struct {
	*graceHarness
	record *recordKeeper
	vault  *fakeVault
	files  *fakeObjectPurger
	apps   *fakeAppPurger
	bucket *pausedBucket
}

func newRecordLab(t *testing.T, mode domain.DeploymentMode) *recordLab {
	t.Helper()
	l := &recordLab{graceHarness: newGraceHarness(t), vault: newFakeVault(), files: &fakeObjectPurger{}, apps: &fakeAppPurger{}}
	if mode == domain.ModeDocker {
		l.deleter.keys = []string{"backups/" + graceProject + "/base/b1/data.tar.gz"}
	}
	row := l.row(t)
	row.DeploymentMode = mode
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := l.vault.Put(vaultCredentialPath(graceProject, "admin"), map[string]string{"password": "stored"}); err != nil {
		t.Fatal(err)
	}
	// A teardown is due from the real clock on.
	l.now = time.Now().Add(time.Hour)
	files, ok := l.store.(*storage.FileSystemStore)
	if !ok {
		t.Fatalf("the lab's store is a %T", l.store)
	}
	l.record = &recordKeeper{FileSystemStore: files, left: l.left}
	l.svc.store = l.record
	l.svc.SetVault(l.vault)
	l.svc.SetObjectPurger(l.files)
	l.svc.SetAppPurger(l.apps)
	return l
}

func (l *recordLab) left() []string {
	var left []string
	if len(l.deleter.remaining()) > 0 {
		left = append(left, "backups")
	}
	if len(l.files.purgedProjects()) == 0 {
		left = append(left, "files")
	}
	if len(l.apps.purgedProjects()) == 0 {
		left = append(left, "apps")
	}
	if secrets, _ := l.vault.List(vaultProjectPrefix(graceProject)); len(secrets) > 0 {
		left = append(left, "passwords")
	}
	return left
}

func (l *recordLab) status(t *testing.T) string {
	t.Helper()
	if row := l.row(t); row != nil {
		return row.Status
	}
	return ""
}

// stopAtThePurge deletes the project with its backups while the bucket refuses, then lets the bucket answer again.
func (l *recordLab) stopAtThePurge(t *testing.T, remove func() error) {
	t.Helper()
	l.deleter.deleteErr = errors.New("bucket unavailable")
	if err := remove(); err == nil {
		t.Fatal("a delete whose bucket refuses answered done")
	} else if got := l.status(t); got != string(domain.StatusBackupsPendingDelete) {
		t.Fatalf("setup: %v, the project reads %q, want %s", err, got, domain.StatusBackupsPendingDelete)
	}
	l.deleter.deleteErr = nil
}

func (l *recordLab) removeWithBackups() error {
	return l.svc.DeprovisionWithOptions(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)})
}

func (l *recordLab) pauseTheBucket() {
	l.bucket = &pausedBucket{fakeObjectDeleter: l.deleter, entered: make(chan struct{}), leave: make(chan struct{})}
	l.svc.SetBackupPurger(NewBackupPurger(StaticBackupStorage(testBackupCreds()), "backups/",
		func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return l.bucket, nil }))
}

func (l *recordLab) wantGoneWithItsRecordLast(t *testing.T) {
	t.Helper()
	if got := l.status(t); got != "" || l.record.removed != 1 || len(l.record.found) != 0 {
		t.Fatalf("project reads %q, record removed %d times with %v still to go; want it removed once, last",
			got, l.record.removed, l.record.found)
	}
}

const byTheTimer = "by the timer"

var errNotFinished = errors.New("the pass did not finish the project")

// purgeWays are the ways a purge that was refused is done again.
func purgeWays() map[string]func(*recordLab) error {
	return map[string]func(*recordLab) error{
		"by hand": func(l *recordLab) error {
			_, err := l.svc.PurgeBackups(context.Background(), graceProject)
			return err
		},
		byTheTimer: func(l *recordLab) error {
			if !slices.Contains(l.svc.RetryFailedRollbacks(context.Background()), graceProject) {
				return errNotFinished
			}
			return nil
		},
		"by the sweep": func(l *recordLab) error {
			if !slices.Contains(l.svc.RunDueDeletions(context.Background()).Deleted, graceProject) {
				return errNotFinished
			}
			return nil
		},
	}
}

// deleteWays are the ways a project goes with its backups.
func deleteWays() map[string]func(*recordLab) error {
	ctx := context.Background()
	return map[string]func(*recordLab) error{
		"deleted now":      func(l *recordLab) error { return l.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{}) },
		"dropped by staff": (*recordLab).removeWithBackups,
		"its create failed": func(l *recordLab) error {
			row, _ := l.store.FindByProjectID(graceProject)
			row.Status = string(domain.StageFailed)
			return errors.Join(l.store.Update(row), l.removeWithBackups())
		},
		"its seven days are over": func(l *recordLab) error {
			_, err := l.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)})
			l.now = l.now.Add(DeletionGracePeriod + time.Minute)
			if report := l.svc.RunDueDeletions(ctx); err != nil || len(report.Failed) == 0 {
				return err
			}
			return errNotFinished
		},
	}
}

func TestThePurgeRemovesTheRecordLast(t *testing.T) {
	for _, mode := range []domain.DeploymentMode{domain.ModeK8s, domain.ModeDocker} {
		for deleted, remove := range deleteWays() {
			for way, purge := range purgeWays() {
				t.Run(string(mode)+"/"+deleted+"/"+way, func(t *testing.T) {
					l := newRecordLab(t, mode)
					l.stopAtThePurge(t, func() error { return remove(l) })
					if err := purge(l); err != nil {
						t.Fatal(err)
					}
					l.wantGoneWithItsRecordLast(t)
				})
			}
		}
	}
}

// A mode with no platform backups has nothing to purge; the rest of its teardown is the same.
func TestThePurgeOfAModeWithoutBackupsRemovesTheRecordLast(t *testing.T) {
	for way, purge := range purgeWays() {
		t.Run(way, func(t *testing.T) {
			l := newRecordLab(t, domain.DeploymentMode("unwired"))
			l.deleter.keys = nil
			if _, err := l.store.BeginDeletion(graceProject, DeleteBackupsOption(true)); err != nil {
				t.Fatal(err)
			}
			if err := l.store.RecordDeletionFailure(graceProject, domain.StatusBackupsPendingDelete, domain.DeletionStepDeleteBackups, "refused"); err != nil {
				t.Fatal(err)
			}
			if err := purge(l); err != nil {
				t.Fatal(err)
			}
			l.wantGoneWithItsRecordLast(t)
		})
	}
}

// refusals are the steps after the purge, each refusing until it is healed.
func refusals() map[string]func(l *recordLab) (heal func()) {
	refused := errors.New("refused")
	return map[string]func(*recordLab) func(){
		domain.DeletionStepDeleteObjects: func(l *recordLab) func() {
			l.files.err = refused
			return func() { l.files.err = nil }
		},
		domain.DeletionStepDeleteApps: func(l *recordLab) func() {
			l.apps.err = refused
			return func() { l.apps.err = nil }
		},
		domain.DeletionStepDeleteVault: func(l *recordLab) func() {
			l.svc.SetVault(&errVault{refused})
			return func() { l.svc.SetVault(l.vault) }
		},
	}
}

func (l *recordLab) wantKeptAt(t *testing.T, step string) {
	t.Helper()
	row := l.row(t)
	if row == nil || row.Status != string(domain.StatusDeleting) || row.DeletionStep != step || row.DeletionError == "" {
		t.Fatalf("row %+v, want it DELETING at %s", row, step)
	}
}

func (l *recordLab) sweepFinishes(t *testing.T) {
	t.Helper()
	if report := l.svc.RunDueDeletions(context.Background()); len(report.Deleted) != 1 || l.status(t) != "" {
		t.Fatalf("the next pass: %+v, the project reads %q", report, l.status(t))
	}
}

// A step that fails keeps the record; the next pass goes on from there.
func TestThePurgeKeepsTheRecordUntilEveryStepIsDone(t *testing.T) {
	for step, refuse := range refusals() {
		for way, purge := range purgeWays() {
			t.Run(step+"/"+way, func(t *testing.T) {
				l := newRecordLab(t, domain.ModeK8s)
				l.stopAtThePurge(t, l.removeWithBackups)
				heal := refuse(l)
				if err := purge(l); err == nil {
					t.Fatal("answered done while a step refused")
				}
				l.wantKeptAt(t, step)
				heal()
				l.sweepFinishes(t)
				l.wantGoneWithItsRecordLast(t)
			})
		}
	}
}

// The timer waits for a sealed vault with the record in place, and finishes once it is open.
func TestThePurgeByTheTimerWaitsForASealedVault(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	byTimer := purgeWays()[byTheTimer]
	l.svc.SetVault(&sealedVault{})
	if err := byTimer(l); !errors.Is(err, errNotFinished) || l.status(t) != string(domain.StatusBackupsPendingDelete) {
		t.Fatalf("with a sealed vault: %v, the project reads %q", err, l.status(t))
	}
	l.svc.SetVault(l.vault)
	if err := byTimer(l); err != nil {
		t.Fatal(err)
	}
	l.wantGoneWithItsRecordLast(t)
}

// While one purge is at work a delete, a second purge and the timer find the project busy and change nothing.
func TestThePurgeHoldsTheProject(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	l.pauseTheBucket()
	done := make(chan error, 1)
	go func() {
		_, err := l.svc.PurgeBackups(context.Background(), graceProject)
		done <- err
	}()
	<-l.bucket.entered

	deleteErr := l.removeWithBackups()
	_, purgeErr := l.svc.PurgeBackups(context.Background(), graceProject)
	finished := l.svc.RetryFailedRollbacks(context.Background())
	status, removed := l.status(t), l.record.removed
	close(l.bucket.leave)
	if err := <-done; err != nil {
		t.Fatalf("the purge at work: %v", err)
	}
	if !errors.Is(deleteErr, ErrProjectOperationRunning) || !errors.Is(purgeErr, ErrProjectOperationRunning) || len(finished) != 0 {
		t.Fatalf("beside it: delete %v, purge %v, timer %v; want all told that it is busy", deleteErr, purgeErr, finished)
	}
	if status != string(domain.StatusBackupsPendingDelete) || removed != 0 {
		t.Fatalf("beside it the project read %q, record removed %d times", status, removed)
	}
	l.wantGoneWithItsRecordLast(t)
}

// A purge asked for while another operation holds the project does not begin.
func TestThePurgeByHandWaitsForTheProjectLease(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	release, claimed, err := l.svc.claimer().Claim(context.Background(), graceProject, OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	listed := l.deleter.listCalls
	_, err = l.svc.PurgeBackups(context.Background(), graceProject)
	if !errors.Is(err, ErrProjectOperationRunning) || l.deleter.listCalls != listed {
		t.Fatalf("got %v after %d listings, want busy and none", err, l.deleter.listCalls-listed)
	}
	release()
	if deleted, err := l.svc.PurgeBackups(context.Background(), graceProject); err != nil || deleted != 1 {
		t.Fatalf("once it is free: %d objects, %v", deleted, err)
	}
	l.wantGoneWithItsRecordLast(t)
}

// Many passes at once remove the record once.
func TestManyPurgesAtOnceRemoveTheRecordOnce(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	var passes sync.WaitGroup
	for range 8 {
		for _, purge := range purgeWays() {
			passes.Go(func() {
				err := purge(l)
				if err != nil && !errors.Is(err, errNotFinished) && !errors.Is(err, ErrProjectOperationRunning) &&
					!errors.Is(err, ErrBackupsNotPendingDelete) && !errors.Is(err, ErrProjectNotFound) {
					t.Errorf("one of many: %v", err)
				}
			})
		}
	}
	passes.Wait()
	l.wantGoneWithItsRecordLast(t)
}

// claimsInTurn runs between, once, before the second claim, and refuses that claim with its error.
type claimsInTurn struct {
	ProjectOperationClaimer
	claims  int
	between func() error
}

func (c *claimsInTurn) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if c.claims++; c.claims == 2 {
		if err := c.between(); err != nil {
			return nil, false, err
		}
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

// A delete that finished the project between the purge and the rest leaves nothing to do, which is no failure.
func TestThePurgeIsDoneWhenADeleteFinishedTheProject(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	l.svc.SetOperationClaimer(&claimsInTurn{ProjectOperationClaimer: newInProcessOperationClaimer(), between: l.removeWithBackups})
	if deleted, err := l.svc.PurgeBackups(context.Background(), graceProject); err != nil || deleted != 1 {
		t.Fatalf("%d objects, %v; want 1 and done", deleted, err)
	}
	l.wantGoneWithItsRecordLast(t)
}

// A purge whose server stops before the rest began keeps the record, and the timer finishes it.
func TestThePurgeCutBeforeTheRestIsFinishedByTheTimer(t *testing.T) {
	l := newRecordLab(t, domain.ModeK8s)
	l.stopAtThePurge(t, l.removeWithBackups)
	stopped := errors.New("the server stopped")
	l.svc.SetOperationClaimer(&claimsInTurn{ProjectOperationClaimer: newInProcessOperationClaimer(), between: func() error { return stopped }})
	if _, err := l.svc.PurgeBackups(context.Background(), graceProject); !errors.Is(err, stopped) || l.status(t) != string(domain.StatusBackupsPendingDelete) {
		t.Fatalf("cut off: %v, the project reads %q", err, l.status(t))
	}
	if err := purgeWays()[byTheTimer](l); err != nil {
		t.Fatal(err)
	}
	l.wantGoneWithItsRecordLast(t)
}

// Backups the customer keeps are never a purge's: the project never reads BACKUPS_PENDING_DELETE, wherever it stops.
func TestThePurgeLeavesKeptBackupsAlone(t *testing.T) {
	for step, refuse := range refusals() {
		t.Run(step, func(t *testing.T) {
			l := newRecordLab(t, domain.ModeK8s)
			heal := refuse(l)
			keep := DeprovisionOptions{DeleteBackups: DeleteBackupsOption(false)}
			if err := l.svc.DeprovisionWithOptions(context.Background(), graceProject, keep); err == nil {
				t.Fatal("answered done while a step refused")
			}
			l.wantKeptAt(t, step)
			_, err := l.svc.PurgeBackups(context.Background(), graceProject)
			if done := l.svc.RetryFailedRollbacks(context.Background()); len(done) != 0 || !errors.Is(err, ErrBackupsNotPendingDelete) {
				t.Fatalf("by hand: %v, the timer took %v; want it refused and none", err, done)
			}
			heal()
			l.sweepFinishes(t)
			if len(l.deleter.remaining()) != 1 || l.deleter.listCalls != 0 {
				t.Fatalf("kept backups %v after %d listings, want them untouched", l.deleter.remaining(), l.deleter.listCalls)
			}
		})
	}
}

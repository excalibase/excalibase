//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type endlessBackups struct{ endless map[string]bool }

func (b endlessBackups) BackupsConfigured(string) (bool, error) { return true, nil }
func (b endlessBackups) TriggerManualBackup(_ context.Context, id string) (map[string]interface{}, error) {
	return map[string]interface{}{"id": "bk-" + id}, nil
}
func (b endlessBackups) LatestBackupID(_ context.Context, id string) (string, error) {
	return "bk-" + id, nil
}
func (b endlessBackups) BackupStatus(_ context.Context, id, _ string) (string, error) {
	if b.endless[id] {
		return "IN_PROGRESS", nil
	}
	return "COMPLETED", nil
}

// poolLab is one server: the real services over the real lease pools.
type poolLab struct {
	t       *testing.T
	store   storage.InstanceStore
	pauses  *PauseService
	prov    *ProvisioningService
	apps    *AppDeployService
	exports ExportLocker
	mu      sync.Mutex
	wg      sync.WaitGroup
}

func nestingClaims(pg *pgstore.Store) ProjectOperationClaimer {
	return NewNestingOperationClaimer(pg.LifecycleLock, pg.InnerLock, pgstore.InnerLockConns(20))
}

func newPoolLab(t *testing.T, endless map[string]bool) *poolLab {
	pg := startPlatformPostgres(t)
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claims := nestingClaims(pg)
	l := &poolLab{t: t, store: store}
	l.pauses = NewPauseService(PauseServiceConfig{Instances: store, Backups: endlessBackups{endless}, Claimer: claims,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: &slowPauser{up: map[string]bool{},
			before: func(string) { time.Sleep(3 * time.Second) }}},
		Poller: provisioner.NewPoller(50*time.Millisecond, 5*time.Minute)})
	l.prov = &ProvisioningService{store: store}
	l.prov.SetOperationClaimer(claims)
	l.apps = &AppDeployService{claimer: claims, deployLeaseWait: defaultDeployLeaseWait, lifecycleLeaseWait: defaultLifecycleLeaseWait}
	l.exports = NewLeaseExportLocker(pg.LifecycleLock)
	return l
}

// do runs one order as a request would; a refusal fails the test.
func (l *poolLab) do(who string, f func(ctx context.Context) error) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := f(ctx); err != nil {
			l.t.Errorf("%s refused: %v", who, err)
		}
	}()
}

func (l *poolLab) allDoneWithin(d time.Duration) bool {
	done := make(chan struct{})
	go func() { l.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func heldFor(release func(), err error, takes time.Duration) error {
	if err == nil {
		time.Sleep(takes)
		release()
	}
	return err
}

func (l *poolLab) create(id string, takes time.Duration) {
	l.do("create "+id, func(ctx context.Context) error {
		release, err := l.prov.holdCreate(ctx, id)
		return heldFor(release, err, takes)
	})
}

func (l *poolLab) resume(id, org, form string) {
	addProject(l.t, l.store, "", id, org, "PAUSED")
	l.do("resume "+id, func(ctx context.Context) error {
		done := make(chan error, 1)
		if form == "Studio" {
			if _, err := l.pauses.StartResume(ctx, id, func(e error) { done <- e }); err != nil {
				return err
			}
			return <-done
		}
		return l.pauses.Resume(ctx, id)
	})
}

// everyOther is one order of every other kind of caller of the lease pool.
func (l *poolLab) everyOther() {
	for _, id := range []string{"late-pause", "late-restore", "late-resize"} {
		addProject(l.t, l.store, "", id, "o-"+id, "ACTIVE")
	}
	l.create("late-create", 2*time.Second)
	l.do("pause", func(ctx context.Context) error { return l.pauses.Pause(ctx, "late-pause", "manual") })
	l.do("restore", func(ctx context.Context) error {
		_, release, err := l.prov.holdProject(ctx, "late-restore", OperationRestore, requireActive)
		return heldFor(release, err, 2*time.Second)
	})
	l.do("resize", func(ctx context.Context) error {
		_, release, err := l.prov.holdProject(ctx, "late-resize", OperationResize, requireActive)
		return heldFor(release, err, time.Second)
	})
	l.do("deploy", func(ctx context.Context) error {
		release, err := l.apps.holdAppForDeploy(ctx, "p", "app1")
		return heldFor(release, err, time.Second)
	})
	l.do("stop an app", func(ctx context.Context) error {
		release, err := l.apps.holdAppForLifecycle(ctx, "p", "app2", OperationPause)
		return heldFor(release, err, time.Second)
	})
	l.do("export", func(ctx context.Context) error {
		release, ok, err := l.exports.TryLock(ctx, "p")
		if err == nil && !ok {
			err = errors.New("held")
		}
		return heldFor(release, err, time.Second)
	})
	l.do("delete now", func(ctx context.Context) error {
		release, err := l.prov.holdLifecycle(ctx, "gone")
		return heldFor(release, err, time.Second)
	})
}

// 14 resumes beside creates that were first and take 20 s, then one of every other caller.
func TestEveryCallerOfTheLeasePoolIsServed(t *testing.T) {
	for _, form := range []string{"API", "Studio"} {
		for _, creates := range []int{2, 3, 5} {
			t.Run(fmt.Sprintf("%s_%d", form, creates), func(t *testing.T) {
				t.Parallel()
				l := newPoolLab(t, nil)
				for i := range creates {
					l.create(fmt.Sprintf("c%d", i), 20*time.Second)
				}
				time.Sleep(500 * time.Millisecond)
				for i := range 14 {
					l.resume(fmt.Sprintf("b%d", i), ownOrg(i), form)
				}
				time.Sleep(time.Second)
				l.everyOther()
				l.wg.Wait()
			})
		}
	}
}

// The other way round: 5 creates of 10 s that come a second after 14 resumes.
func TestCreatesAfterResumesAreServed(t *testing.T) {
	for _, form := range []string{"API", "Studio"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			l := newPoolLab(t, nil)
			for i := range 14 {
				l.resume(fmt.Sprintf("b%d", i), ownOrg(i), form)
			}
			time.Sleep(time.Second)
			for i := range 5 {
				l.create(fmt.Sprintf("c%d", i), 10*time.Second)
			}
			l.wg.Wait()
		})
	}
}

// Eight deletions with five apps each, beside two runs that hold a lease and need a second one, and two creates
// that never end.
func TestRunsThatNeedASecondLeaseEnd(t *testing.T) {
	l := newPoolLab(t, nil)
	end := make(chan struct{})
	for i := range 2 {
		release, err := l.prov.holdCreate(context.Background(), fmt.Sprintf("endless%d", i))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	defer close(end)
	stopFiveApps := func(id string) func(context.Context) error {
		return func(ctx context.Context) error {
			errs := make(chan error, 5)
			for a := range 5 {
				go func() {
					release, err := l.apps.holdAppForLifecycle(ctx, id, fmt.Sprintf("app%d", a), OperationPause)
					errs <- heldFor(release, err, 500*time.Millisecond)
				}()
			}
			var all error
			for range 5 {
				all = errors.Join(all, <-errs)
			}
			return all
		}
	}
	for i := range 8 {
		id := fmt.Sprintf("d%d", i)
		addProject(t, l.store, "", id, ownOrg(i), "ACTIVE")
		l.do("delete "+id, func(ctx context.Context) error { return l.pauses.PauseForDeletion(ctx, id, stopFiveApps(id)) })
	}
	for i := range 2 {
		id := fmt.Sprintf("two%d", i)
		l.do(id, func(ctx context.Context) error {
			ctx = watchLease(ctx)
			release, err := l.prov.holdCreate(ctx, id)
			if err != nil {
				return err
			}
			defer release()
			time.Sleep(300 * time.Millisecond)
			second, err := l.apps.holdAppForDeploy(ctx, id, "app")
			return heldFor(second, err, time.Second)
		})
	}
	if !l.allDoneWithin(40 * time.Second) {
		t.Fatal("not done after 40 s: they wait for each other")
	}
}

// pauseThemAll asks a pause of every project of one customer; each asker leaves after 40 s.
func (l *poolLab) pauseThemAll(ids map[string]bool, form string) {
	for id := range ids {
		addProject(l.t, l.store, "", id, "big", "ACTIVE")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			if form == "API" {
				_ = l.pauses.Pause(ctx, id, "manual")
			} else {
				_, _ = l.pauses.StartPause(ctx, id, "manual", nil)
			}
		}()
	}
}

// Ten last backups of one customer that never end, 14 others and two creates.
func TestOthersPassEndlessBackupsOnTheRealPool(t *testing.T) {
	for _, form := range []string{"API", "Studio"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			endless := map[string]bool{}
			for i := range 10 {
				endless[fmt.Sprintf("a%d", i)] = true
			}
			l := newPoolLab(t, endless)
			l.pauseThemAll(endless, form)
			time.Sleep(time.Second)
			for i := range 14 {
				l.resume(fmt.Sprintf("b%d", i), ownOrg(i), form)
			}
			l.create("c0", 5*time.Second)
			l.create("c1", 5*time.Second)
			if !l.allDoneWithin(40 * time.Second) {
				t.Error("others are kept out for 40 s")
			}
		})
	}
}

// A lease of either pool keeps everybody else out, a server that knows only the first pool too.
func TestBothPoolsShareTheKeys(t *testing.T) {
	pg := startPlatformPostgres(t)
	old := NewAdvisoryOperationClaimer(pg.LifecycleLock)
	now := nestingClaims(pg)
	ctx := watchLease(context.Background())
	first, ok, err := now.Claim(ctx, "project", OperationDeletion)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer first()
	app, ok, err := now.Claim(ctx, "app", OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err = old.Claim(context.Background(), "app", OperationDeploy); ok || err != nil {
		t.Errorf("an older server got in beside it: %v %v", ok, err)
	}
	app()
	release, ok, err := old.Claim(context.Background(), "app", OperationDeploy)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err = now.Claim(ctx, "app", OperationPause); ok || err != nil {
		t.Errorf("got in beside an older server: %v %v", ok, err)
	}
	release()
}

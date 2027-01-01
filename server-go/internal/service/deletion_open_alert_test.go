package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldWatcherCluster is a cluster whose change watcher does not go while held is set.
type heldWatcherCluster struct {
	*failingExecCluster
	held bool
}

func (c *heldWatcherCluster) UninstallHelmChart(_ context.Context, _, release string) error {
	if release != "excalibase-watcher" || !c.held {
		return nil
	}
	return errors.New("uninstall excalibase-watcher: not seen to be gone in time: context deadline exceeded")
}

// stopsAtOnce is a database that stops when asked, so that only the watcher can hold the stop.
type stopsAtOnce struct {
	*provisioner.PostgreSQLProvisioner
}

func (stopsAtOnce) Pause(context.Context, string, string) error                   { return nil }
func (stopsAtOnce) WorkloadStopped(context.Context, string, string) (bool, error) { return true, nil }

// openDeletionRig is a running project whose watcher cannot be removed, with the alerts staff get.
type openDeletionRig struct {
	svc       *ProvisioningService
	store     *storage.FileSystemStore
	cluster   *heldWatcherCluster
	database  *provisioner.PostgreSQLProvisioner
	alerts    *AlertingService
	mails     *mailCountingNotifier
	escalator *RetryEscalator
	start     time.Time
}

func newOpenDeletionRig(t *testing.T) *openDeletionRig {
	t.Helper()
	_, store, mock := setupProvisioningTest(t)
	r := &openDeletionRig{store: store, alerts: NewAlertingService(t.TempDir()), mails: &mailCountingNotifier{},
		cluster: &heldWatcherCluster{failingExecCluster: &failingExecCluster{MockClient: mock}, held: true}}
	r.database = provisioner.NewPostgreSQLProvisioner(r.cluster, "")
	r.svc = NewProvisioningService(store, provisioner.NewFactory(r.database), r.cluster)
	r.svc.SetOrgStore(testOrgs())
	r.svc.SetVault(newFakeVault())
	withBackupTarget(t, r.svc)
	r.svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	r.escalator = NewRetryEscalator(r.alerts, r.mails, DefaultRetryAlertAfter)
	r.svc.SetRetryEscalator(r.escalator)
	r.cluster.SetupPostgreSQLMock(graceProject, "org1-"+graceProject, 1)
	r.cluster.Namespaces["org1-"+graceProject] = true
	saveActiveProject(t, r.svc, graceProject)
	return r
}

// at runs the sweeps of a server as they stand this long after the deletion began.
func (r *openDeletionRig) at(after time.Duration) {
	now := r.start.Add(after)
	r.svc.SetDeletionClock(func() time.Time { return now })
	r.svc.rollbackRetries.now = func() time.Time { return now }
	r.svc.RunDueDeletions(context.Background())
	r.svc.RetryFailedRollbacks(context.Background())
}

// told fails the test unless staff were told of the open deletion and of its end this often.
func (r *openDeletionRig) told(t *testing.T, after time.Duration, raised, cleared int) {
	t.Helper()
	if r.mails.raised != raised || r.mails.cleared != cleared {
		t.Fatalf("after %s: staff told %d times and told of the end %d times, want %d and %d", after, r.mails.raised, r.mails.cleared, raised, cleared)
	}
	if open := openPlatformAlerts(t, r.alerts)[openDeletionPrefix+graceProject]; open != (raised > cleared) {
		t.Fatalf("after %s: the alert is open: %t", after, open)
	}
}

func (r *openDeletionRig) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := r.store.FindByProjectID(graceProject)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// deleteNow begins the removal, which fails at the watcher.
func (r *openDeletionRig) deleteNow(t *testing.T) {
	t.Helper()
	if err := r.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err == nil {
		t.Fatal("the removal ended although the watcher stays")
	}
	r.start = time.Now()
}

func TestARemovalThatCannotEndIsToldToStaffAfterAnHour(t *testing.T) {
	r := newOpenDeletionRig(t)
	r.deleteNow(t)
	for _, after := range []time.Duration{15 * time.Minute, 30 * time.Minute, 45 * time.Minute} {
		r.at(after)
		r.told(t, after, 0, 0)
	}
	r.at(time.Hour)
	r.told(t, time.Hour, 1, 0)
	if row := r.row(t); row == nil || row.Status != string(domain.StatusDeleting) {
		t.Fatalf("the project does not wait in its removal: %+v", row)
	}
}

func TestADeletionWhoseStopCannotEndIsToldToStaffAfterAnHour(t *testing.T) {
	r := newOpenDeletionRig(t)
	pauses := NewPauseService(PauseServiceConfig{Instances: r.store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: stopsAtOnce{r.database}}, Backups: &fakeBackupTrigger{}})
	pauses.SetBackgroundRunner(func(run func()) { run() })
	r.svc.SetDeletionPauser(pauses)
	// The answer of the click does not matter: the stop is recorded and goes on by itself.
	_, _ = r.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	r.start = time.Now()
	if row := r.row(t); row.Status != string(domain.StatusPausing) {
		t.Fatalf("the project is %s, want it held in its stop", row.Status)
	}
	idle := newIdleFixture(t)
	var now time.Time
	stops := NewIdlePauseScheduler(IdlePauseSchedulerConfig{Instances: r.store, Activity: idle.activity, Tiers: tierResolverForTest,
		Pauser: pauses, Resumer: idle.resumer, Notifier: idle.notifier, Audit: idle.audit, Lock: &fakeLeaderLock{},
		Now: func() time.Time { return now }, IdleDisabled: true, Escalator: r.escalator})
	sweep := func(after time.Duration) {
		now = r.start.Add(after)
		idle.runOn(t, stops)
		r.at(after)
	}
	sweep(45 * time.Minute)
	r.told(t, 45*time.Minute, 0, 0)
	sweep(time.Hour)
	r.told(t, time.Hour, 1, 0)

	r.cluster.held = false
	sweep(24 * time.Hour)
	if row := r.row(t); row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("the project is %s, want it to wait for its date once its stop is through", row.Status)
	}
	r.told(t, 24*time.Hour, 1, 1)
}

func TestAnOpenDeletionIsToldOnceAndClosedWhenItEnds(t *testing.T) {
	r := newOpenDeletionRig(t)
	r.deleteNow(t)
	for after := time.Hour; after <= 4*time.Hour; after += DefaultDeletionSweepInterval {
		r.at(after)
		r.told(t, after, 1, 0)
	}
	if slices.Contains(r.cluster.Calls, "DeleteNamespace:org1-"+graceProject) {
		t.Fatal("the steps after the part that stays were run")
	}
	r.cluster.held = false
	r.at(5 * time.Hour)
	if row := r.row(t); row != nil {
		t.Fatalf("the project is still there: %s", row.Status)
	}
	r.told(t, 5*time.Hour, 1, 1)
}

// A removal may start long after its date, because the platform was down or something held it.
func TestARemovalThatStartsLateIsNotToldDuringItsFirstTry(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*domain.DatabaseInstance)
		raised int
	}{
		"first try":                  {func(*domain.DatabaseInstance) {}, 0},
		"first try over an hour old": {func(row *domain.DatabaseInstance) { row.UpdatedAt.Time = time.Now().Add(-2 * time.Hour) }, 1},
		"a try failed":               {func(row *domain.DatabaseInstance) { row.DeletionStep = "watcher" }, 1},
		"a try was cut off":          {func(row *domain.DatabaseInstance) { row.PauseAttempts = 1 }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newOpenDeletionRig(t)
			row, due := r.row(t), time.Now().Add(-10*time.Hour)
			row.Status, row.DeletionDueAt = string(domain.StatusDeleting), &due
			row.UpdatedAt = &domain.FlexTime{Time: time.Now()}
			tc.change(row)
			r.svc.alertOpenDeletions(context.Background(), []*domain.DatabaseInstance{row})
			r.told(t, 0, tc.raised, 0)
		})
	}
}

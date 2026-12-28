package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1370: once a restored database has been opened to customers, the safety copy is never put back over
// it: what they have written since would be lost. The recovery pass finishes what did not.

// applyShut creates the cluster anew, shut, the way a replace does.
func applyShut(ctx context.Context, lab *mysqlAdapterLab) error {
	return lab.mock.ApplyCRD(ctx, k8s.MOCOClusterGVR, mysqlSourceNS, k8s.WithRestoreShut(lab.mock.CRDs[sourceClusterKey].DeepCopy()))
}

// openedWorld is an in-place world whose database a real MySQL adapter shuts and opens.
type openedWorld struct {
	*inPlaceWorld
	lab *mysqlAdapterLab
}

func (o openedWorld) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	if err := applyShut(ctx, o.lab); err != nil {
		return err
	}
	return o.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

func (o openedWorld) AdmitCustomers(ctx context.Context, _ *domain.DatabaseInstance) error {
	return o.lab.adapter.AdmitCustomers(ctx, o.lab.source)
}

func (o openedWorld) FinishOpening(ctx context.Context, _ *domain.DatabaseInstance) error {
	return o.lab.adapter.FinishOpening(ctx, o.lab.source)
}

// pass is the recovery pass's finisher as the backup service makes it: the cluster, then the project's login.
func (o openedWorld) pass(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := o.FinishOpening(ctx, inst); err != nil {
		return err
	}
	return o.Probe(ctx, inst.ProjectID)
}

// hookedKube runs around every write of the MySQL cluster, and can lose an answer or stop reading.
type hookedKube struct {
	k8s.KubeClient
	mock *k8s.MockClient
	// onOpening runs before the write that opens is sent.
	onOpening func()
	// refuses fails that write without sending it.
	refuses error
	// cancel is our run being told to stop as the write lands: its answer is lost.
	cancel context.CancelFunc
	// blind makes the cluster unreadable once the write was sent.
	blind, sent bool
}

func (k *hookedKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	opening := gvr == k8s.MOCOClusterGVR && !k8s.ShutForRestore(o)
	if !opening {
		return k.mock.UpdateCRD(ctx, gvr, ns, o)
	}
	if k.onOpening != nil {
		k.onOpening()
	}
	if k.refuses != nil {
		return k.refuses
	}
	err := k.mock.UpdateCRD(ctx, gvr, ns, o)
	k.sent = true
	if k.cancel != nil {
		k.cancel()
		return context.Canceled
	}
	if k.blind {
		return errInjectedStop
	}
	return err
}

func (k *hookedKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if k.blind && k.sent && gvr == k8s.MOCOClusterGVR {
		return nil, errInjectedStop
	}
	return k.mock.GetCRD(ctx, gvr, ns, name)
}

type openedLab struct {
	openedWorld
	restorer *InPlaceRestore
	told     *alerts
	kube     *hookedKube
}

func newOpenedLab(t *testing.T) openedLab {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	if err := applyShut(context.Background(), lab); err != nil {
		t.Fatal(err)
	}
	kube := &hookedKube{KubeClient: lab.mock, mock: lab.mock}
	lab.adapter.kube = kube
	told := &alerts{}
	restorer.alerter = told
	return openedLab{openedWorld: openedWorld{inPlaceWorld: w, lab: lab}, restorer: restorer, told: told, kube: kube}
}

func (o openedLab) restore(ctx context.Context) error {
	return o.restorer.Restore(ctx, o.openedWorld, "proj-a", restoreAt())
}

func (o openedLab) shut() bool { return k8s.ShutForRestore(o.lab.mock.CRDs[sourceClusterKey]) }

func (o openedLab) recovery() *ProvisioningService {
	s := recoveryOf(o.inPlaceWorld, o.inPlaceWorld)
	s.SetRestoreAlerter(o.told)
	s.SetRestoreOpeningFinisher(o.pass, func(context.Context, *domain.DatabaseInstance) { o.record("first-backup") }, o.inPlaceWorld)
	return s
}

func requireStoppedOpen(t *testing.T, o openedLab) *domain.DatabaseInstance {
	t.Helper()
	row := stopRowOf(t, o.inPlaceWorld)
	if got := restoreSteps(o.inPlaceWorld, "replace"); got != 1 {
		t.Fatalf("replaced %d times: what was written after the opening is gone (%v)", got, o.calls)
	}
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped || !openingRecorded(row) {
		t.Fatalf("project %s %s, records %s", row.Status, row.CurrentStep, row.RollbackLog)
	}
	return row
}

func requireRunning(t *testing.T, o openedLab) {
	t.Helper()
	row := stopRowOf(t, o.inPlaceWorld)
	if row.Status != string(domain.StatusActive) || row.FailureReason != "" || openingRecorded(row) {
		t.Fatalf("project %s %q, records %s", row.Status, row.FailureReason, row.RollbackLog)
	}
}

var failingAfterTheOpening = map[string]func(openedLab){
	"the database is never reported serving": func(o openedLab) {
		o.lab.mock.AutoReconcileClusters = false
		unstructured.RemoveNestedField(o.lab.mock.CRDs[sourceClusterKey].Object, "status")
	},
	"the restored logins do not work": func(o openedLab) { o.probeErrs = []error{errInjectedStop} },
}

// Test 1.
func TestNothingIsPutBackOverADatabaseThatWasOpened(t *testing.T) {
	for name, fail := range failingAfterTheOpening {
		t.Run(name, func(t *testing.T) {
			o := newOpenedLab(t)
			fail(o)
			err := o.restore(context.Background())
			var answer *InPlaceRestoreError
			if !errors.As(err, &answer) || !strings.Contains(answer.Public, "in backup safety-1") {
				t.Fatalf("Restore = %v", err)
			}
			if row := requireStoppedOpen(t, o); row.FailureReason != answer.Public {
				t.Errorf("the project says %q", row.FailureReason)
			}
			if !slices.Equal(o.told.raised, []string{"proj-a"}) {
				t.Errorf("staff told %v", o.told.raised)
			}
		})
	}
}

// Test 2: our run is told to stop while the write that opens lands.
func TestARunStoppedWhileTheOpeningWriteLandsPutsNothingBack(t *testing.T) {
	o := newOpenedLab(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.kube.cancel = cancel
	if err := o.restore(ctx); err == nil {
		t.Fatal("want the restore to say it is not finished")
	}
	requireStoppedOpen(t, o)
}

func TestAClusterThatCannotBeReadAfterTheOpeningCountsAsOpened(t *testing.T) {
	o := newOpenedLab(t)
	o.kube.blind = true
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	requireStoppedOpen(t, o)
}

func TestACopyIsStillPutBackWhereTheDatabaseNeverOpened(t *testing.T) {
	o := newOpenedLab(t)
	o.kube.refuses = errors.New("mysqlclusters is forbidden")
	err := o.restore(context.Background())
	if err == nil || restoreSteps(o.inPlaceWorld, "replace") != 2 || !o.shut() {
		t.Fatalf("err %v, replaced %d times", err, restoreSteps(o.inPlaceWorld, "replace"))
	}
}

// Test 3: our server stops around the write that opens. What it leaves is the row at the replacing step, the
// record, and a cluster that is shut or open.
func TestOurServerStoppingAroundTheOpening(t *testing.T) {
	o := newOpenedLab(t)
	var atTheWrite *domain.DatabaseInstance
	o.kube.onOpening = func() { atTheWrite = stopRowOf(t, o.inPlaceWorld).Clone() }
	if err := o.restore(context.Background()); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	requireRunning(t, o)
	if atTheWrite == nil || !openingRecorded(atTheWrite) || atTheWrite.CurrentStep != domain.RestoreStepReplacing {
		t.Fatalf("the record is not there before the write that opens: %+v", atTheWrite)
	}
	for name, moment := range map[string]struct{ shut, serving bool }{
		"before the write": {shut: true}, "during the write, not serving yet": {}, "after the write": {serving: true},
	} {
		t.Run(name, func(t *testing.T) {
			requireAfterOurServerDied(t, atTheWrite.Clone(), moment.shut, moment.serving)
		})
	}
}

// requireAfterOurServerDied runs the pass on what a server that stopped at that moment leaves behind.
func requireAfterOurServerDied(t *testing.T, left *domain.DatabaseInstance, shut, serving bool) {
	t.Helper()
	died := newOpenedLab(t)
	if err := died.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	if !shut {
		openCluster(t, died.lab)
	}
	want := domain.StatusActive
	if serving {
		markRestored(t, died.lab)
	} else {
		want = domain.StatusRestoring
		died.lab.mock.AutoReconcileClusters = false
		unstructured.RemoveNestedField(died.lab.mock.CRDs[sourceClusterKey].Object, "status")
	}
	died.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	row := stopRowOf(t, died.inPlaceWorld)
	if row.Status != string(want) || died.shut() != shut || restoreSteps(died.inPlaceWorld, "replace") != 0 {
		t.Errorf("project %s, shut %v", row.Status, died.shut())
	}
}

func openCluster(t *testing.T, lab *mysqlAdapterLab) {
	t.Helper()
	opened, changed := k8s.WithoutRestoreShut(lab.mock.CRDs[sourceClusterKey])
	if !changed {
		t.Fatal("the cluster was not shut")
	}
	lab.mock.CRDs[sourceClusterKey] = opened
}

// markRestored has the cluster report what MOCO reports of one it has finished restoring.
func markRestored(t *testing.T, lab *mysqlAdapterLab) {
	t.Helper()
	if err := lab.mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, mysqlSourceNS, lab.mock.CRDs[sourceClusterKey].DeepCopy()); err != nil {
		t.Fatal(err)
	}
}

// stoppedAfterOpening is a restore whose logins did not work, the way the pass finds it.
func stoppedAfterOpening(t *testing.T) openedLab {
	t.Helper()
	o := newOpenedLab(t)
	o.probeErrs = []error{errInjectedStop}
	_ = o.restore(context.Background())
	requireStoppedOpen(t, o)
	return o
}

func TestThePassMarksTheProjectRunningOnlyOnceItsLoginWorks(t *testing.T) {
	o := stoppedAfterOpening(t)
	o.probeErrs = []error{errInjectedStop}
	recovery := o.recovery()
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireStoppedOpen(t, o)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
	if !hasEntry(o.calls, "observed:ACTIVE") || !hasEntry(o.calls, "first-backup") {
		t.Errorf("pools not told, or the rebuilt database not backed up: %v", o.calls)
	}
}

// A project that is broken in another way does not become running (EXC-1171).
func TestThePassLeavesAProjectBrokenInAnotherWayStopped(t *testing.T) {
	broken := map[string]func(openedLab, *domain.DatabaseInstance){
		"writes are still stopped": func(o openedLab, row *domain.DatabaseInstance) {
			row.RollbackLog, _ = withWritesStopped(row.RollbackLog, "run-1")
			o.resumeErrs = []error{errInjectedStop, errInjectedStop}
		},
		"no record of an opening": func(_ openedLab, row *domain.DatabaseInstance) {
			row.RollbackLog, _ = withOpening(row.RollbackLog, false)
		},
		"being deleted":          func(_ openedLab, row *domain.DatabaseInstance) { row.Status = string(domain.StatusDeleting) },
		"the cluster is gone":    func(o openedLab, _ *domain.DatabaseInstance) { delete(o.lab.mock.CRDs, sourceClusterKey) },
		"the cluster reads fail": func(o openedLab, _ *domain.DatabaseInstance) { o.kube.blind, o.kube.sent = true, true },
	}
	for name, breaks := range broken {
		t.Run(name, func(t *testing.T) {
			o := stoppedAfterOpening(t)
			row := stopRowOf(t, o.inPlaceWorld)
			breaks(o, row)
			if err := o.instances.Update(row); err != nil {
				t.Fatal(err)
			}
			o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
			if got := stopRowOf(t, o.inPlaceWorld); got.Status == string(domain.StatusActive) {
				t.Errorf("project marked running, records %s", got.RollbackLog)
			}
		})
	}
}

// Two of our servers run the pass at once, or a customer's restore holds the project: one at a time.
func TestTheRecoveryPassRunsOnceOnAProject(t *testing.T) {
	o := stoppedAfterOpening(t)
	claims := newInProcessOperationClaimer()
	entered, leave := make(chan struct{}), make(chan struct{})
	finished := 0
	var servers []*ProvisioningService
	for range 2 {
		s := recoveryOf(o.inPlaceWorld, claims)
		s.SetRestoreOpeningFinisher(func(context.Context, *domain.DatabaseInstance) error {
			// Only the first waits: a second one let in is counted, not stuck.
			if finished++; finished == 1 {
				close(entered)
				<-leave
			}
			return nil
		}, func(context.Context, *domain.DatabaseInstance) {})
		servers = append(servers, s)
	}
	done := make(chan struct{})
	go func() { servers[0].RecoverInterruptedInPlaceRestores(context.Background()); close(done) }()
	<-entered
	servers[1].RecoverInterruptedInPlaceRestores(context.Background())
	if _, claimed, _ := claims.Claim(context.Background(), "proj-a", OperationRestore); claimed {
		t.Error("a restore could start while the pass finishes the project")
	}
	close(leave)
	<-done
	if finished != 1 {
		t.Errorf("finished %d times", finished)
	}
	requireRunning(t, o)
}

// The customer restores again instead of waiting: the earlier record says nothing about the new database.
func TestARestoreOverAStoppedOpenDatabaseForgetsTheEarlierOpening(t *testing.T) {
	o := stoppedAfterOpening(t)
	o.replaceErrs = []error{errInjectedStop}
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if row := stopRowOf(t, o.inPlaceWorld); openingRecorded(row) || row.Status != string(domain.StatusRestoring) {
		t.Errorf("project %s, records %s", row.Status, row.RollbackLog)
	}
}

func TestASafetyCopyPutBackIsNotPutOverOrLeftForGood(t *testing.T) {
	o := newOpenedLab(t)
	o.replaceErrs = []error{errors.New("never became ready")}
	o.probeErrs = []error{errInjectedStop}
	if err := o.restore(context.Background()); err == nil || !strings.Contains(err.Error(), "safety-1") {
		t.Fatalf("Restore = %v", err)
	}
	row := stopRowOf(t, o.inPlaceWorld)
	if restoreSteps(o.inPlaceWorld, "replace") != 2 || !openingRecorded(row) || row.Status != string(domain.StatusRestoring) {
		t.Fatalf("calls %v, project %s, records %s", o.calls, row.Status, row.RollbackLog)
	}
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
}

// The platform database refuses the record: the database stays shut, and the copy is put back as before.
func TestNothingIsOpenedWithoutItsRecord(t *testing.T) {
	o := newOpenedLab(t)
	o.restorer.instances = refusingOpening{o.instances}
	o.restorer.after = immediately
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if !o.shut() {
		t.Error("opened without a record of it")
	}
}

func TestTheBackupServiceFinishesWithTheLoginCheck(t *testing.T) {
	lab := newOpenedLab(t)
	svc, world := backupServiceWith(t, labAdapter{MySQLBackupAdapter: lab.lab.adapter, source: lab.lab.source})
	inst := inPlaceProject()
	inst.DeploymentMode = domain.ModeK8s
	if err := svc.FinishOpening(context.Background(), inst); err == nil {
		t.Fatal("finished with no way to check the login")
	}
	svc.SetInPlaceRestore(NewInPlaceRestore(InPlaceRestoreConfig{Projects: world, Instances: world.instances, Probe: world}))
	if err := svc.FinishOpening(context.Background(), inst); !errors.Is(err, errNotOpened) {
		t.Fatalf("a shut database: %v", err)
	}
	openCluster(t, lab.lab)
	markRestored(t, lab.lab)
	world.probeErrs = []error{errInjectedStop}
	if err := svc.FinishOpening(context.Background(), inst); !errors.Is(err, errInjectedStop) {
		t.Fatalf("a login that fails: %v", err)
	}
	if err := svc.FinishOpening(context.Background(), inst); err != nil {
		t.Fatalf("got %v", err)
	}
}

func TestBackingUpAnOpenedDatabaseDoesWhatItCan(t *testing.T) {
	lab := newOpenedLab(t)
	svc, world := backupServiceWith(t, labAdapter{MySQLBackupAdapter: lab.lab.adapter, source: lab.lab.source})
	inst := inPlaceProject()
	inst.DeploymentMode = domain.ModeDocker
	svc.BackUpOpened(context.Background(), inst) // no adapter for it: only logged
	inst.DeploymentMode = domain.ModeK8s
	svc.BackUpOpened(context.Background(), inst) // no restores wired: nothing to do
	restorer := NewInPlaceRestore(InPlaceRestoreConfig{Projects: world, Instances: world.instances, Probe: world})
	svc.SetInPlaceRestore(restorer)
	lab.lab.adapter.SetReadyPoller(provisioner.NewPoller(time.Millisecond, 20*time.Millisecond))
	svc.BackUpOpened(context.Background(), inst)
	restorer.newBackups.Wait()
}

// labAdapter answers for the test's project with the lab's cluster.
type labAdapter struct {
	*MySQLBackupAdapter
	source *domain.DatabaseInstance
}

func (a labAdapter) FinishOpening(ctx context.Context, _ *domain.DatabaseInstance) error {
	return a.MySQLBackupAdapter.FinishOpening(ctx, a.source)
}

// refusingOpening is a platform database that refuses every write of the record.
type refusingOpening struct{ storage.InstanceStore }

func (s refusingOpening) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	if openingRecorded(inst) {
		return errInjectedStop
	}
	return s.InstanceStore.UpdateIfStatus(inst, status)
}

// refusingRunning is a platform database that refuses one write of a restore's run.
type refusingRunning struct {
	storage.InstanceStore
	refused *bool
}

func (s refusingRunning) UpdateRestoreRun(inst *domain.DatabaseInstance, step, rollbackLog string) error {
	if !*s.refused {
		*s.refused = true
		return errInjectedStop
	}
	return s.InstanceStore.UpdateRestoreRun(inst, step, rollbackLog)
}

func TestThePassTriesAgainWhenTheProjectCannotBeMarkedRunning(t *testing.T) {
	o := stoppedAfterOpening(t)
	o.instances = refusingRunning{InstanceStore: o.instances, refused: new(bool)}
	recovery := o.recovery()
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireStoppedOpen(t, o)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
}

// A check that never answers must not hold the project, which refuses its customer a restore meanwhile.
func TestThePassGivesUpACheckThatNeverAnswers(t *testing.T) {
	o := stoppedAfterOpening(t)
	recovery := o.recovery()
	recovery.SetRestoreOpeningFinisher(func(ctx context.Context, _ *domain.DatabaseInstance) error {
		if _, bounded := ctx.Deadline(); !bounded {
			return errors.New("the check has no end")
		}
		return nil
	}, func(context.Context, *domain.DatabaseInstance) {})
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
}

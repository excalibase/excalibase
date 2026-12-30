package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// rowsWorld is openedWorld with what the real MySQL adapter also has: the cluster's identity and whether it
// ever opened. Rows are what customers wrote into the open database; a copy keeps them, a replace removes them.
type rowsWorld struct {
	openedWorld
	beforeReplace func(n int)
	replaceErr    func(n int) error
	replaced      int
	rows, saved   int
	lost, made    int
}

func (w *rowsWorld) DatabaseIdentity(ctx context.Context, _ *domain.DatabaseInstance) (string, bool, error) {
	return w.lab.adapter.DatabaseIdentity(ctx, w.lab.source)
}

func (w *rowsWorld) NeverOpened(ctx context.Context, _ *domain.DatabaseInstance) (bool, error) {
	return w.lab.adapter.NeverOpened(ctx, w.lab.source)
}

func (w *rowsWorld) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	w.saved = w.rows
	return w.openedWorld.TakeSafetyBackup(ctx, inst)
}

func (w *rowsWorld) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	w.replaced++
	if w.beforeReplace != nil {
		w.beforeReplace(w.replaced)
	}
	if w.replaceErr != nil {
		if err := w.replaceErr(w.replaced); err != nil {
			return err
		}
	}
	w.lost += w.rows - w.saved
	w.rows, w.saved = 0, 0
	w.lab.mock.StrictCRDUpdates = false
	defer func() { w.lab.mock.StrictCRDUpdates = true }()
	if err := w.openedWorld.ReplaceDatabase(ctx, inst, target); err != nil {
		return err
	}
	w.identify()
	return nil
}

// identify gives the cluster just made what the API server gives it.
func (w *rowsWorld) identify() {
	w.made++
	c := w.lab.mock.CRDs[sourceClusterKey].DeepCopy()
	c.SetUID(types.UID(fmt.Sprintf("cluster-%d", w.made)))
	c.SetResourceVersion("1")
	w.lab.mock.CRDs[sourceClusterKey] = c
}

func newRowsWorld(t *testing.T) (openedLab, *rowsWorld) {
	t.Helper()
	o := newOpenedLab(t)
	// The customer's own database, open, before any restore.
	openCluster(t, o.lab)
	markRestored(t, o.lab)
	w := &rowsWorld{openedWorld: o.openedWorld}
	w.identify()
	o.lab.mock.StrictCRDUpdates = true
	return o, w
}

// lateKube answers the write that opens with a timeout and keeps it: it lands when land is called, and is
// refused like any other write if the cluster was written since it was read.
type lateKube struct {
	k8s.KubeClient
	mock    *k8s.MockClient
	pending *unstructured.Unstructured
	// onRead runs once, right after the first read that follows the timeout.
	onRead func()
}

func (k *lateKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if gvr == k8s.MOCOClusterGVR && !k8s.ShutForRestore(o) && k.pending == nil {
		k.pending = o.DeepCopy()
		return errors.New("etcdserver: request timed out")
	}
	return k.mock.UpdateCRD(ctx, gvr, ns, o)
}

func (k *lateKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	c, err := k.mock.GetCRD(ctx, gvr, ns, name)
	if gvr == k8s.MOCOClusterGVR && k.pending != nil && k.onRead != nil {
		read, land := c.DeepCopy(), k.onRead
		k.onRead = nil
		land()
		return read, err
	}
	return c, err
}

// timedOutOpening is a restore whose opening write timed out and lands when land is first able to.
func timedOutOpening(t *testing.T) (openedLab, *rowsWorld, *lateKube, func()) {
	t.Helper()
	o, w := newRowsWorld(t)
	late := &lateKube{KubeClient: o.lab.mock, mock: o.lab.mock}
	o.lab.adapter.kube = late
	landed := false
	land := func() {
		if late.pending == nil || landed {
			return
		}
		if o.lab.mock.UpdateCRD(context.Background(), k8s.MOCOClusterGVR, mysqlSourceNS, late.pending) == nil {
			landed, w.rows = true, 3
		}
	}
	return o, w, late, land
}

func TestAnOpeningWriteThatLandsLateLosesNothing(t *testing.T) {
	moments := map[string]func(*rowsWorld, *lateKube, func()){
		"after the next look at the cluster": func(_ *rowsWorld, late *lateKube, land func()) { late.onRead = land },
		"just before a second replace": func(w *rowsWorld, _ *lateKube, land func()) {
			w.beforeReplace = func(n int) {
				if n == 2 {
					land()
				}
			}
		},
	}
	for moment, arm := range moments {
		t.Run(moment, func(t *testing.T) {
			o, w, late, land := timedOutOpening(t)
			arm(w, late, land)
			// The write is tried again (EXC-1395), so the run may finish where the late one did not land first.
			_ = o.restorer.Restore(context.Background(), w, "proj-a", restoreAt())
			land() // where nothing looked again, it lands after the run
			if w.lost > 0 || w.replaced != 1 || o.shut() {
				t.Errorf("rows lost %d, replaced %d, shut %v", w.lost, w.replaced, o.shut())
			}
			o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
			requireRunning(t, o)
		})
	}
}

// A write Kubernetes refused was still sent: nothing is put back, and a restore is the way on.
func TestARefusedOpeningWritePutsNothingBackAndCanBeRestoredAgain(t *testing.T) {
	o := newOpenedLab(t)
	o.kube.refuses = errors.New("mysqlclusters is forbidden")
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	requireStoppedOpen(t, o)
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireStoppedOpen(t, o)
	o.kube.refuses = nil
	if err := o.restore(context.Background()); err != nil {
		t.Fatalf("a second restore: %v", err)
	}
	requireRunning(t, o)
}

// unreachableWhile is a pod that cannot be reached while down says so.
type unreachableWhile struct {
	*writablePods
	down func() bool
}

func (f *unreachableWhile) StreamExecInPod(ctx context.Context, ns, pod, container string, cmd []string, in io.Reader, out io.Writer) error {
	if f.down() {
		return errInjectedStop
	}
	return f.writablePods.StreamExecInPod(ctx, ns, pod, container, cmd, in, out)
}

func TestACopyIsStillPutBackWhereTheOpeningWasNeverSent(t *testing.T) {
	o := newOpenedLab(t)
	o.lab.adapter.SetPodStreamer(&unreachableWhile{o.lab.shut, func() bool { return restoreSteps(o.inPlaceWorld, "replace") < 2 }})
	err := o.restore(context.Background())
	if err == nil || restoreSteps(o.inPlaceWorld, "replace") != 2 {
		t.Fatalf("err %v, calls %v", err, o.calls)
	}
	if row := stopRowOf(t, o.inPlaceWorld); row.Status != string(domain.StatusActive) || o.shut() {
		t.Errorf("project %s, shut %v", row.Status, o.shut())
	}
}

// The customer restores again over a stopped open database and nothing is replaced: the pass still starts it.
func TestASecondRestoreThatReplacesNothingLeavesTheProjectToThePass(t *testing.T) {
	for _, how := range []string{"refused before the replace", "our server dies before the replace"} {
		t.Run(how, func(t *testing.T) {
			o, w := newRowsWorld(t)
			o.probeErrs = []error{errInjectedStop}
			_ = o.restorer.Restore(context.Background(), w, "proj-a", restoreAt())
			requireStoppedOpen(t, o)
			var died *domain.DatabaseInstance
			w.replaceErr = func(int) error {
				died = stopRowOf(t, o.inPlaceWorld).Clone()
				return notReplaced(errInjectedStop)
			}
			_ = o.restorer.Restore(context.Background(), w, "proj-a", restoreAt())
			if how == "our server dies before the replace" {
				if err := o.instances.Update(died); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
			}
			requireRunning(t, o)
		})
	}
}

// A second restore that failed after rebuilding leaves a shut database, which the pass does not start.
func TestARestoreThatFailedAfterRebuildingLeavesTheShutDatabaseAlone(t *testing.T) {
	o := stoppedAfterOpening(t)
	o.replaceErrs = []error{errInjectedStop}
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	if row := stopRowOf(t, o.inPlaceWorld); row.Status != string(domain.StatusRestoring) || !o.shut() {
		t.Errorf("project %s, shut %v", row.Status, o.shut())
	}
}

func TestThePassDoesNotStartAClusterBeingRemoved(t *testing.T) {
	o := stoppedAfterOpening(t)
	now := metav1.Now()
	o.lab.mock.CRDs[sourceClusterKey].SetDeletionTimestamp(&now)
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireStoppedOpen(t, o)
}

func TestASafetyCopyPutBackThatCouldNotBeCheckedSaysSo(t *testing.T) {
	o := newOpenedLab(t)
	o.replaceErrs = []error{errors.New("the restore job failed")}
	o.probeErrs = []error{errInjectedStop}
	err := o.restore(context.Background())
	var answer *InPlaceRestoreError
	if !errors.As(err, &answer) {
		t.Fatalf("Restore = %v", err)
	}
	row := stopRowOf(t, o.inPlaceWorld)
	for _, said := range []string{answer.Public, row.FailureReason} {
		if !strings.Contains(said, "We put your data from before it back") || strings.Contains(said, "put your data in place") ||
			firstNamedBackup(said) != "safety-1" {
			t.Errorf("said %q", said)
		}
	}
}

// refusingWhile is a platform database that refuses writes while on: every one of the record, with err.
type refusingWhile struct {
	storage.InstanceStore
	on  *bool
	err error
}

func (s refusingWhile) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	if *s.on && openingRecorded(inst) {
		return s.err
	}
	return s.InstanceStore.UpdateIfStatus(inst, status)
}

func refusingLab(t *testing.T, err error) (openedLab, *bool) {
	t.Helper()
	o, on := newOpenedLab(t), new(bool)
	*on = true
	o.restorer.instances = refusingWhile{o.instances, on, err}
	o.restorer.after = immediately
	return o, on
}

// Nothing restored is opened without its record; the copy put back is, as nothing is put over it.
func TestACopyIsPutBackWhileThePlatformDatabaseRefusesWrites(t *testing.T) {
	o, _ := refusingLab(t, errInjectedStop)
	var replacedAtOpening []int
	o.kube.onOpening = func() { replacedAtOpening = append(replacedAtOpening, restoreSteps(o.inPlaceWorld, "replace")) }
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	row := stopRowOf(t, o.inPlaceWorld)
	if !slices.Equal(replacedAtOpening, []int{2}) || o.shut() || row.Status != string(domain.StatusActive) {
		t.Errorf("opened after %v replaces, shut %v, project %s", replacedAtOpening, o.shut(), row.Status)
	}
}

func TestACopyIsNotOpenedOnARowThatIsNotOurs(t *testing.T) {
	o, _ := refusingLab(t, storage.ErrProjectStatusChanged)
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if !o.shut() {
		t.Error("opened on a row someone else holds")
	}
}

func TestACopyOpenedWithoutItsRecordIsRecordedOnceWritesReturn(t *testing.T) {
	o, on := refusingLab(t, errInjectedStop)
	o.kube.onOpening = func() { *on = false }
	o.probeErrs = []error{errInjectedStop}
	if err := o.restore(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
}

func TestThePassWaitsForEveryServer(t *testing.T) {
	for _, down := range []int64{-1, 2} {
		o := newOpenedLab(t)
		openCluster(t, o.lab)
		if err := unstructured.SetNestedField(o.lab.mock.CRDs[sourceClusterKey].Object, int64(3), "spec", "replicas"); err != nil {
			t.Fatal(err)
		}
		markRestored(t, o.lab)
		if down >= 0 {
			o.lab.mock.WildcardPodReady = false
			for i := range int64(3) {
				o.lab.mock.PodReady[mysqlSourceNS+"/"+k8s.MySQLPodName(domain.NewInfraNames(mysqlSourceProject), i)] = i != down
			}
		}
		err := o.lab.adapter.FinishOpening(context.Background(), o.lab.source)
		if (err == nil) != (down < 0) {
			t.Errorf("server down %d: %v", down, err)
		}
	}
}

func TestThePassLooksAtTheServersForHalfAMinuteOnly(t *testing.T) {
	o := newOpenedLab(t)
	openCluster(t, o.lab)
	o.lab.mock.AutoReconcileClusters = false
	unstructured.RemoveNestedField(o.lab.mock.CRDs[sourceClusterKey].Object, "status")
	start := time.Unix(0, 0)
	clock, passed := start, make(chan time.Time)
	close(passed)
	poller := o.lab.adapter.poller
	poller.Interval, poller.Timeout = time.Second, time.Hour
	poller.Now = func() time.Time { return clock }
	poller.After = func(d time.Duration) <-chan time.Time { clock = clock.Add(d); return passed }
	o.lab.adapter.SetReadyPoller(poller)
	if err := o.lab.adapter.FinishOpening(context.Background(), o.lab.source); err == nil {
		t.Fatal("want an error")
	}
	if took := clock.Sub(start); took != finishOpeningLimit {
		t.Errorf("looked for %s", took)
	}
}

type publishedEvents struct{ projects []string }

func (p *publishedEvents) PublishPolicyChange(_ context.Context, e domain.PolicyChangeEvent) {
	p.projects = append(p.projects, e.ProjectID)
}

func (p *publishedEvents) PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error {
	p.PublishPolicyChange(ctx, evt)
	return nil
}

func TestThePassClosesTheStaffAlertAndTellsTheDataPlane(t *testing.T) {
	o := stoppedAfterOpening(t)
	recovery, published := o.recovery(), &publishedEvents{}
	recovery.SetProjectEventPublisher(published)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
	if !slices.Equal(o.told.closed, []string{"proj-a"}) || !slices.Contains(published.projects, "proj-a") {
		t.Errorf("alert closed for %v, data plane told of %v", o.told.closed, published.projects)
	}
}

// changingClaimer lets something happen to the row between the pass's first look and its lease.
type changingClaimer struct{ change func() }

func (c changingClaimer) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	c.change()
	return func() {}, true, nil
}

func TestThePassLooksAgainOnceItHoldsTheProject(t *testing.T) {
	o := stoppedAfterOpening(t)
	recovery, checked := o.recovery(), false
	recovery.SetOperationClaimer(changingClaimer{func() {
		row := stopRowOf(t, o.inPlaceWorld)
		row.Status = string(domain.StatusDeleting)
		if err := o.instances.Update(row); err != nil {
			t.Fatal(err)
		}
	}})
	recovery.SetRestoreOpeningFinisher(func(context.Context, *domain.DatabaseInstance) error { checked = true; return nil },
		func(context.Context, *domain.DatabaseInstance) {})
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	if checked {
		t.Error("checked a project that was no longer to be finished")
	}
}

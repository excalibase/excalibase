package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1388: EXC-1370 for Postgres and DocumentDB. Once the write that takes the shut lines out of the cluster
// was sent, nothing is put back over the database.

// pgOpened is an in-place world whose database the real Kubernetes adapter shuts and opens. rows are what
// customers wrote into the open database; a replace removes them.
type pgOpened struct {
	*inPlaceWorld
	adapter  *K8sBackupAdapter
	mock     *k8s.MockClient
	kube     *pgKube
	source   *domain.DatabaseInstance
	rows     *int
	lost     *int
	restorer *InPlaceRestore
	told     *alerts
}

func (o pgOpened) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	if err := o.inPlaceWorld.ReplaceDatabase(ctx, inst, target); err != nil {
		return err
	}
	*o.lost, *o.rows = *o.lost+*o.rows, 0
	o.mock.CRDs[srcCluster] = k8s.WithUnmatchedHold(o.mock.CRDs[srcCluster])
	return nil
}

func (o pgOpened) AdmitCustomers(ctx context.Context, _ *domain.DatabaseInstance) error {
	return o.adapter.AdmitCustomers(ctx, o.source)
}

func (o pgOpened) shut() bool {
	_, held := k8s.WithoutUnmatchedHold(o.mock.CRDs[srcCluster])
	return held
}

// pgFinishing is pgOpened of an adapter that can finish an opening later.
type pgFinishing struct {
	pgOpened
	finisher openingFinisher
}

func (o pgFinishing) FinishOpening(ctx context.Context, _ *domain.DatabaseInstance) error {
	return o.finisher.FinishOpening(ctx, o.source)
}

func (o pgOpened) cluster() InPlaceCluster {
	if f, ok := any(o.adapter).(openingFinisher); ok {
		return pgFinishing{o, f}
	}
	return o
}

// pgKube is the API server around the write that opens.
type pgKube struct {
	k8s.KubeClient
	mock *k8s.MockClient
	// onOpening runs before the write that opens is sent.
	onOpening func()
	// answer is what that write answers; lands says whether it landed all the same.
	answer error
	lands  bool
	cancel context.CancelFunc
	// unreadable fails the reads of the cluster while it says so.
	unreadable func() bool
	// held is an instance whose file still has the shut lines.
	held bool
	// longest is the most time a command in the instance was given.
	longest time.Duration
}

func (k *pgKube) ExecInPodStdin(ctx context.Context, ns, pod, container string, cmd []string, stdin string) (string, error) {
	if until, ok := ctx.Deadline(); ok {
		k.longest = max(k.longest, time.Until(until))
	} else {
		k.longest = time.Hour
	}
	if k.held && stdin == hbaAdmittedSQL {
		return "f\n", nil
	}
	return k.mock.ExecInPodStdin(ctx, ns, pod, container, cmd, stdin)
}

func (k *pgKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	_, held := k8s.WithoutUnmatchedHold(o)
	if gvr != k8s.CNPGClusterGVR || held {
		return k.mock.UpdateCRD(ctx, gvr, ns, o)
	}
	if k.onOpening != nil {
		k.onOpening()
	}
	if k.answer != nil && !k.lands {
		return k.answer
	}
	if err := k.mock.UpdateCRD(ctx, gvr, ns, o); err != nil {
		return err
	}
	if k.cancel != nil {
		k.cancel()
		return context.Canceled
	}
	return k.answer
}

func (k *pgKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if k.unreadable != nil && gvr == k8s.CNPGClusterGVR && k.unreadable() {
		return nil, errInjectedStop
	}
	return k.mock.GetCRD(ctx, gvr, ns, name)
}

var pgTypes = map[string]bool{"Postgres": false, "DocumentDB": true}

func forEachPgType(t *testing.T, run func(t *testing.T, documentDB bool)) {
	for name, documentDB := range pgTypes {
		t.Run(name, func(t *testing.T) { run(t, documentDB) })
	}
}

func newPgOpened(t *testing.T, documentDB bool) pgOpened {
	t.Helper()
	project := inPlaceProject()
	project.DocumentDB = documentDB
	w, restorer := newInPlaceWorld(t, project)
	adapter, mock := inPlaceAdapter(t, "completed")
	mock.ExecAnswerStdin = func(string) (string, error) { return "t\n", nil }
	kube := &pgKube{KubeClient: mock, mock: mock}
	adapter.k8sClient = kube
	source := backedUpSource()
	source.DocumentDB = documentDB
	told := &alerts{}
	restorer.alerter, restorer.after = told, immediately
	return pgOpened{inPlaceWorld: w, adapter: adapter, mock: mock, kube: kube, source: source,
		rows: new(int), lost: new(int), restorer: restorer, told: told}
}

func (o pgOpened) restore(ctx context.Context) error {
	return o.restorer.Restore(ctx, o.cluster(), "proj-a", restoreAt())
}

// pass runs the recovery pass with the finisher as the backup service makes it, and reports capture restarts.
func (o pgOpened) pass(ctx context.Context) (restarted *int) {
	restarted = new(int)
	s := recoveryOf(o.inPlaceWorld, o.inPlaceWorld)
	s.SetRestoreAlerter(o.told)
	s.SetRestoreCaptureRestarter(func(context.Context, *domain.DatabaseInstance) error { *restarted++; return nil })
	s.SetRestoreOpeningFinisher(func(ctx context.Context, inst *domain.DatabaseInstance) error {
		f, ok := o.cluster().(openingFinisher)
		if !ok {
			return errors.New("cannot check")
		}
		if err := f.FinishOpening(ctx, inst); err != nil {
			return err
		}
		return o.Probe(ctx, inst.ProjectID)
	}, func(context.Context, *domain.DatabaseInstance) { o.record("first-backup") }, o.inPlaceWorld)
	// The pass that starts the project leaves the capture to the next one.
	s.RecoverInterruptedInPlaceRestores(ctx)
	s.RecoverInterruptedInPlaceRestores(ctx)
	return restarted
}

// customerWrites has rows land once the database is open.
func (o pgOpened) customerWrites() {
	o.kube.onOpening = func() {
		if restoreSteps(o.inPlaceWorld, "replace") == 1 {
			*o.rows = 3
		}
	}
}

func requireKept(t *testing.T, o pgOpened) *domain.DatabaseInstance {
	t.Helper()
	if got := restoreSteps(o.inPlaceWorld, "replace"); got != 1 || *o.lost != 0 {
		t.Fatalf("replaced %d times, %d rows customers wrote are gone", got, *o.lost)
	}
	row := stopRowOf(t, o.inPlaceWorld)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped || !openingRecorded(row) {
		t.Fatalf("project %s %s, records %s", row.Status, row.CurrentStep, row.RollbackLog)
	}
	return row
}

func requirePgRunning(t *testing.T, o pgOpened) {
	t.Helper()
	row := stopRowOf(t, o.inPlaceWorld)
	if row.Status != string(domain.StatusActive) || row.FailureReason != "" || openingRecorded(row) {
		t.Fatalf("project %s %q, records %s", row.Status, row.FailureReason, row.RollbackLog)
	}
}

// failPgAfterSending are the ways a run fails once the opening write was sent. Each returns the run's context.
var failPgAfterSending = map[string]func(pgOpened) context.Context{
	"the answer is lost": func(o pgOpened) context.Context {
		o.kube.answer, o.kube.lands = errInjectedStop, true
		return context.Background()
	},
	"the write times out and lands later": func(o pgOpened) context.Context {
		o.kube.answer = errors.New("etcdserver: request timed out")
		return context.Background()
	},
	"our run is cancelled as the write lands": func(o pgOpened) context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		o.kube.cancel = cancel
		return ctx
	},
	"the opening cannot be read back": func(o pgOpened) context.Context {
		o.mock.ExecAnswerStdin = func(sql string) (string, error) {
			if sql == hbaAdmittedSQL {
				return "", errInjectedStop
			}
			return "t\n", nil
		}
		return context.Background()
	},
	"the logins do not work": func(o pgOpened) context.Context {
		o.probeErrs = []error{errInjectedStop}
		return context.Background()
	},
}

func TestNothingIsPutBackOverAnOpenedPostgres(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		for name, fail := range failPgAfterSending {
			t.Run(name, func(t *testing.T) {
				o := newPgOpened(t, documentDB)
				o.customerWrites()
				requireStoppedAndSaid(t, o, o.restore(fail(o)))
			})
		}
	})
}

func requireStoppedAndSaid(t *testing.T, o pgOpened, err error) {
	t.Helper()
	requireKept(t, o)
	var answer *InPlaceRestoreError
	if !errors.As(err, &answer) || !strings.Contains(answer.Public, "in backup safety-1") {
		t.Fatalf("Restore = %v", err)
	}
	if !slices.Equal(o.told.raised, []string{"proj-a"}) {
		t.Errorf("staff told %v", o.told.raised)
	}
}

// The cluster cannot be read before anything was sent: the way back still works.
func TestAPostgresCopyIsStillPutBackWhereTheOpeningWasNeverSent(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		o.kube.unreadable = func() bool { return restoreSteps(o.inPlaceWorld, "replace") == 1 }
		if err := o.restore(context.Background()); err == nil {
			t.Fatal("want an error")
		}
		row := stopRowOf(t, o.inPlaceWorld)
		if restoreSteps(o.inPlaceWorld, "replace") != 2 || row.Status != string(domain.StatusActive) || o.shut() {
			t.Errorf("calls %v, project %s, shut %v", o.calls, row.Status, o.shut())
		}
	})
}

// Kubernetes refuses the write: it was sent, so nothing is put back; the pass leaves the shut database and the
// customer restores again.
func TestARefusedPostgresOpeningPutsNothingBackAndCanBeRestoredAgain(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		o.kube.answer = errors.New("clusters is forbidden")
		if err := o.restore(context.Background()); err == nil {
			t.Fatal("want an error")
		}
		requireKept(t, o)
		o.pass(context.Background())
		requireKept(t, o)
		o.kube.answer = nil
		if err := o.restore(context.Background()); err != nil {
			t.Fatalf("restore again: %v", err)
		}
		requirePgRunning(t, o)
	})
}

// Our server stops around the write: the row at the replacing step, the record, a cluster shut or open.
func TestOurServerStoppingAroundAPostgresOpening(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		var atTheWrite *domain.DatabaseInstance
		o.kube.onOpening = func() { atTheWrite = stopRowOf(t, o.inPlaceWorld).Clone() }
		if err := o.restore(context.Background()); err != nil {
			t.Fatalf("Restore = %v", err)
		}
		if atTheWrite == nil || !openingRecorded(atTheWrite) {
			t.Fatalf("no record before the write that opens: %+v", atTheWrite)
		}
		for name, landed := range map[string]bool{"before the write": false, "after the write": true} {
			t.Run(name, func(t *testing.T) {
				requireAfterOurPgServerDied(t, documentDB, atTheWrite.Clone(), landed)
			})
		}
	})
}

// requireAfterOurPgServerDied runs the pass on what a server that stopped at that moment leaves behind.
func requireAfterOurPgServerDied(t *testing.T, documentDB bool, left *domain.DatabaseInstance, landed bool) {
	t.Helper()
	died := newPgOpened(t, documentDB)
	if err := died.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	if !landed {
		died.mock.CRDs[srcCluster] = k8s.WithUnmatchedHold(died.mock.CRDs[srcCluster])
	}
	restarted := died.pass(context.Background())
	if !landed {
		if row := stopRowOf(t, died.inPlaceWorld); row.Status != string(domain.StatusRestoring) || !died.shut() {
			t.Errorf("project %s, shut %v", row.Status, died.shut())
		}
		return
	}
	requirePgRunning(t, died)
	if *restarted != 1 || !hasEntry(died.calls, "first-backup") {
		t.Errorf("capture restarted %d times, calls %v", *restarted, died.calls)
	}
}

func stoppedPg(t *testing.T, documentDB bool) pgOpened {
	t.Helper()
	o := newPgOpened(t, documentDB)
	o.probeErrs = []error{errInjectedStop}
	_ = o.restore(context.Background())
	requireKept(t, o)
	return o
}

// Three copies with the replicas still joining: the primary serves, as it did for the run.
func TestThePassStartsAnOpenedPostgresWithOneOrThreeCopies(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		for _, copies := range []int64{1, 3} {
			o := stoppedPg(t, documentDB)
			_ = unstructured.SetNestedField(o.mock.CRDs[srcCluster].Object, copies, "spec", "instances")
			o.pass(context.Background())
			requirePgRunning(t, o)
		}
	})
}

func TestThePassLeavesAPostgresThatCannotBeCheckedStopped(t *testing.T) {
	broken := map[string]func(pgOpened){
		"the cluster is gone":    func(o pgOpened) { delete(o.mock.CRDs, srcCluster) },
		"the cluster reads fail": func(o pgOpened) { o.kube.unreadable = func() bool { return true } },
		"the cluster is being removed": func(o pgOpened) {
			now := metav1.Now()
			o.mock.CRDs[srcCluster].SetDeletionTimestamp(&now)
		},
		"the primary does not answer": func(o pgOpened) {
			o.mock.ExecAnswerStdin = func(string) (string, error) { return "", errInjectedStop }
		},
	}
	for name, breaks := range broken {
		t.Run(name, func(t *testing.T) {
			o := stoppedPg(t, false)
			breaks(o)
			o.pass(context.Background())
			requireKept(t, o)
		})
	}
}

// pg_hba never says open: the look ends with the time it was given.
func TestTheLookAtAPostgresThatNeverOpensEnds(t *testing.T) {
	o := newPgOpened(t, false)
	o.kube.held = true
	f, ok := o.cluster().(openingFinisher)
	if !ok {
		t.Fatal("cannot check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := f.FinishOpening(ctx, o.source); err == nil || time.Since(started) > 5*time.Second {
		t.Errorf("err %v after %v", err, time.Since(started))
	}
}

// The pass has other projects to get to.
func TestTheLookAtAPostgresIsGivenHalfAMinute(t *testing.T) {
	o := newPgOpened(t, false)
	f, ok := o.cluster().(openingFinisher)
	if !ok {
		t.Fatal("cannot check")
	}
	if err := f.FinishOpening(context.Background(), o.source); err != nil {
		t.Fatal(err)
	}
	if o.kube.longest <= 0 || o.kube.longest > 30*time.Second {
		t.Errorf("a command was given %v", o.kube.longest)
	}
}

// A second restore over a stopped open database replaces nothing: the pass still starts it.
func TestASecondPostgresRestoreThatReplacesNothingLeavesItToThePass(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := stoppedPg(t, documentDB)
		o.replaceErrs = []error{notReplaced(errInjectedStop)}
		if err := o.restore(context.Background()); err == nil {
			t.Fatal("want an error")
		}
		o.pass(context.Background())
		requirePgRunning(t, o)
	})
}

// The copy put back is opened and then fails: it is not put over, and the pass starts it.
func TestAPostgresCopyPutBackIsNotPutOverOrLeftForGood(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		o.replaceErrs = []error{errors.New("never became ready")}
		o.probeErrs = []error{errInjectedStop}
		err := o.restore(context.Background())
		if err == nil || !strings.Contains(err.Error(), "safety-1") || restoreSteps(o.inPlaceWorld, "replace") != 2 {
			t.Fatalf("Restore = %v, calls %v", err, o.calls)
		}
		o.pass(context.Background())
		requirePgRunning(t, o)
	})
}

// The platform database refuses the record (a full disk, say): the restored data is not opened without it.
func TestAPostgresIsNotOpenedWithoutItsRecord(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		on := true
		o.restorer.instances = refusingWhile{o.instances, &on, errInjectedStop}
		var replacedAtOpening []int
		o.kube.onOpening = func() { replacedAtOpening = append(replacedAtOpening, restoreSteps(o.inPlaceWorld, "replace")) }
		if err := o.restore(context.Background()); err == nil {
			t.Fatal("want an error")
		}
		if !slices.Equal(replacedAtOpening, []int{2}) || o.shut() {
			t.Errorf("opened after %v replaces, shut %v", replacedAtOpening, o.shut())
		}
	})
}

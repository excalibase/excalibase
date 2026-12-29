package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1395: the Postgres and DocumentDB replace of a run whose lease is gone removes and creates nothing, and
// no row a customer was told is saved goes with a removal.

// cnpgWorld is the real CloudNativePG adapter over a strict mock, with customers who write whenever the
// database lets them in.
type cnpgWorld struct {
	*inPlaceWorld
	a        *K8sBackupAdapter
	mock     *k8s.MockClient
	kube     *cnpgKube
	src      *domain.DatabaseInstance
	restorer *InPlaceRestore
	// rows are in the database that stands, copied of them in a copy; lost went with a removal, in no copy.
	rows, copied, lost, removals, made int
	standing                           types.UID
}

// cnpgKube looks at the database before every call of the adapter.
type cnpgKube struct {
	k8s.KubeClient
	w      *cnpgWorld
	before func(call string)
	// dead answers every call from here on with a failure, as for a process that stopped.
	dead bool
}

func (k *cnpgKube) on(call string) error {
	k.w.look()
	if k.before != nil {
		k.before(call)
	}
	if k.dead {
		return errInjectedStop
	}
	return nil
}

func (k *cnpgKube) GetCRD(ctx context.Context, g schema.GroupVersionResource, ns, n string) (*unstructured.Unstructured, error) {
	if err := k.on("get " + g.Resource); err != nil {
		return nil, err
	}
	return k.KubeClient.GetCRD(ctx, g, ns, n)
}

func (k *cnpgKube) CRDExists(ctx context.Context, g schema.GroupVersionResource, ns, n string) (bool, error) {
	if err := k.on("exists " + g.Resource); err != nil {
		return false, err
	}
	return k.KubeClient.CRDExists(ctx, g, ns, n)
}

func (k *cnpgKube) UpdateCRD(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	call := "update " + g.Resource
	if _, held := k8s.WithoutUnmatchedHold(o); g == k8s.CNPGClusterGVR && !held && k.w.held() {
		call = "open"
	}
	if err := k.on(call); err != nil {
		return err
	}
	return k.KubeClient.UpdateCRD(ctx, g, ns, o)
}

func (k *cnpgKube) ApplyCRD(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if err := k.on("apply " + g.Resource); err != nil {
		return err
	}
	if g == k8s.CNPGClusterGVR {
		k.w.made++
		o.SetUID(types.UID(fmt.Sprintf("made-%d", k.w.made)))
	}
	return k.KubeClient.ApplyCRD(ctx, g, ns, o)
}

func (k *cnpgKube) DeleteCRD(ctx context.Context, g schema.GroupVersionResource, ns, n string) error {
	if err := k.on("delete " + g.Resource); err != nil {
		return err
	}
	return k.KubeClient.DeleteCRD(ctx, g, ns, n)
}

func (k *cnpgKube) DeleteCRDUnchanged(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if err := k.on("delete " + g.Resource); err != nil {
		return err
	}
	return k.KubeClient.DeleteCRDUnchanged(ctx, g, ns, o)
}

func (k *cnpgKube) GetPods(ctx context.Context, ns, l string) ([]corev1.Pod, error) {
	if err := k.on("pods"); err != nil {
		return nil, err
	}
	return k.KubeClient.GetPods(ctx, ns, l)
}

func (k *cnpgKube) ListPVCs(ctx context.Context, ns string) ([]string, error) {
	if err := k.on("volumes"); err != nil {
		return nil, err
	}
	return k.KubeClient.ListPVCs(ctx, ns)
}

func (k *cnpgKube) ExecInPodStdin(ctx context.Context, ns, pod, container string, cmd []string, in string) (string, error) {
	if err := k.on("exec"); err != nil {
		return "", err
	}
	out, err := k.KubeClient.ExecInPodStdin(ctx, ns, pod, container, cmd, in)
	said := map[bool]string{true: "t\n", false: "f\n"}
	switch in {
	case hbaAdmittedSQL:
		return said[!k.w.held()], err
	case hbaClosedSQL:
		// Reopened under the wait: the run would wait out its limit and fail, so it fails at once here.
		if !k.w.closed() {
			return "", errInjectedStop
		}
		return said[true], err
	case hbaOpenSQL:
		return said[!k.w.closed()], err
	}
	return out, err
}

func (w *cnpgWorld) cluster() *unstructured.Unstructured { return w.mock.CRDs[srcCluster] }

func (w *cnpgWorld) held() bool {
	if w.cluster() == nil {
		return false
	}
	_, held := k8s.WithoutUnmatchedHold(w.cluster())
	return held
}

func (w *cnpgWorld) closed() bool {
	if w.cluster() == nil {
		return false
	}
	_, closed := k8s.WithoutRestoreClosed(w.cluster())
	return closed
}

func (w *cnpgWorld) open() bool { return w.cluster() != nil && !w.held() && !w.closed() }

// look notices a removal, then lets a customer write.
func (w *cnpgWorld) look() {
	var now types.UID
	if w.cluster() != nil {
		now = w.cluster().GetUID()
	}
	if now != w.standing {
		if w.standing != "" {
			w.removals++
		}
		w.lost += w.rows - w.copied
		w.rows, w.copied, w.standing = 0, 0, now
	}
	if w.open() {
		w.rows++
	}
}

func (w *cnpgWorld) StopWrites(ctx context.Context, _ *domain.DatabaseInstance) error {
	return w.a.StopWrites(ctx, w.src)
}

func (w *cnpgWorld) ResumeWrites(ctx context.Context, _ *domain.DatabaseInstance) error {
	defer w.look()
	return w.a.ResumeWrites(ctx, w.src)
}

func (w *cnpgWorld) AdmitCustomers(ctx context.Context, _ *domain.DatabaseInstance) error {
	return w.a.AdmitCustomers(ctx, w.src)
}

func (w *cnpgWorld) FinishOpening(ctx context.Context, _ *domain.DatabaseInstance) error {
	return w.a.FinishOpening(ctx, w.src)
}

func (w *cnpgWorld) DatabaseIdentity(ctx context.Context, _ *domain.DatabaseInstance) (string, bool, error) {
	return w.a.DatabaseIdentity(ctx, w.src)
}

func (w *cnpgWorld) ReplaceDatabase(ctx context.Context, _ *domain.DatabaseInstance, target map[string]interface{}) error {
	w.record("replace")
	return w.a.ReplaceDatabase(ctx, w.src, target)
}

func (w *cnpgWorld) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	w.copied = w.rows
	return "safety-1", nil
}

func newCNPGWorld(t *testing.T, documentDB bool, copies int64) *cnpgWorld {
	t.Helper()
	project := inPlaceProject()
	project.DocumentDB = documentDB
	base, restorer := newInPlaceWorld(t, project)
	a, mock := inPlaceAdapter(t, "completed")
	mock.StrictClusterUpdates = true
	live := mock.CRDs[srcCluster]
	live.SetUID("first")
	live.SetResourceVersion("1")
	if err := unstructured.SetNestedField(live.Object, copies, "spec", "instances"); err != nil {
		t.Fatal(err)
	}
	src := backedUpSource()
	src.DocumentDB = documentDB
	w := &cnpgWorld{inPlaceWorld: base, a: a, mock: mock, src: src, restorer: restorer, standing: "first"}
	w.kube = &cnpgKube{KubeClient: mock, w: w}
	a.k8sClient = w.kube
	restorer.after = immediately
	return w
}

func (w *cnpgWorld) restore() error {
	err := w.restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	w.look()
	return err
}

// otherCopy is the recovery pass of another platform copy, which can take the lease this run lost.
func (w *cnpgWorld) otherCopy() {
	w.loseLease()
	s := recoveryOf(w.inPlaceWorld, w.inPlaceWorld)
	s.SetRestoreWriteResumer(w.ResumeWrites)
	s.RecoverInterruptedInPlaceRestores(context.Background())
}

// atCall runs do before the n-th call from the replacing step on.
func (w *cnpgWorld) atCall(n int, do func()) *string {
	at, seen, busy := new(string), 0, false
	w.kube.before = func(call string) {
		if busy || restoreSteps(w.inPlaceWorld, "replace") == 0 {
			return
		}
		if seen++; seen == n {
			busy, *at = true, call
			do()
			busy = false
		}
	}
	return at
}

// atDelete runs do before every delete of the cluster.
func (w *cnpgWorld) atDelete(do func()) {
	w.kube.before = func(call string) {
		if call == "delete clusters" {
			do()
		}
	}
}

// replaceCalls are the calls of an undisturbed restore from the replacing step on.
func replaceCalls(t *testing.T, build func() *cnpgWorld) []string {
	t.Helper()
	w, calls := build(), []string{}
	w.kube.before = func(call string) {
		if restoreSteps(w.inPlaceWorld, "replace") > 0 {
			calls = append(calls, call)
		}
	}
	if err := w.restore(); err != nil || w.removals == 0 || w.lost != 0 {
		t.Fatalf("an undisturbed restore: %v, removed %d, lost %d", err, w.removals, w.lost)
	}
	return calls
}

// cnpgStarts are the runs walked: a first restore, and one whose copy from before is put back.
var cnpgStarts = map[string]func(*cnpgWorld){
	"restore":  func(*cnpgWorld) {},
	"put back": func(w *cnpgWorld) { w.failOnce = map[string]error{"reapply-credentials": errInjectedStop} },
}

// walkEveryCall disturbs a run at each call of its replace in turn.
func walkEveryCall(t *testing.T, disturb func(*cnpgWorld), check func(t *testing.T, w *cnpgWorld, calls []string, k int, err error)) {
	t.Helper()
	for _, documentDB := range []bool{false, true} {
		for _, copies := range []int64{1, 3} {
			for name, start := range cnpgStarts {
				t.Run(fmt.Sprintf("documentdb=%v/copies=%d/%s", documentDB, copies, name), func(t *testing.T) {
					walkOneRun(t, func() *cnpgWorld {
						w := newCNPGWorld(t, documentDB, copies)
						start(w)
						return w
					}, disturb, check)
				})
			}
		}
	}
}

func walkOneRun(t *testing.T, build func() *cnpgWorld, disturb func(*cnpgWorld),
	check func(t *testing.T, w *cnpgWorld, calls []string, k int, err error)) {
	t.Helper()
	clean := build()
	calls := []string{}
	clean.kube.before = func(call string) {
		if restoreSteps(clean.inPlaceWorld, "replace") > 0 {
			calls = append(calls, call)
		}
	}
	_ = clean.restore()
	for k := 1; k <= len(calls); k++ {
		w := build()
		w.atCall(k, func() { disturb(w) })
		check(t, w, calls, k, w.restore())
	}
}

// requireRestorable restores again, everything healthy, and requires a running open database with no row gone.
func requireRestorable(t *testing.T, w *cnpgWorld, where string) {
	t.Helper()
	w.kube.before, w.kube.dead, w.failOnce = nil, false, nil
	w.loseLease()
	s := recoveryOf(w.inPlaceWorld, w.inPlaceWorld)
	s.SetRestoreWriteResumer(w.ResumeWrites)
	s.RecoverInterruptedInPlaceRestores(context.Background())
	if stopRowOf(t, w.inPlaceWorld).Status != string(domain.StatusActive) {
		if err := w.restore(); err != nil {
			t.Errorf("%s: restoring again: %v", where, err)
		}
	}
	if row := stopRowOf(t, w.inPlaceWorld); row.Status != string(domain.StatusActive) || !w.open() {
		t.Errorf("%s: left %s %s, open %v: %q", where, row.Status, row.CurrentStep, w.open(), row.FailureReason)
	}
	if w.lost != 0 {
		t.Errorf("%s: %d confirmed rows lost", where, w.lost)
	}
}

func TestACNPGRunWhoseLeaseIsGoneRemovesNothing(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w := newCNPGWorld(t, documentDB, 1)
		w.atCall(1, w.loseLease)

		err := w.restore()

		if !errors.Is(err, errRunLost) || w.removals != 0 || w.cluster().GetUID() != "first" {
			t.Errorf("documentdb=%v: removed %d, answer %v", documentDB, w.removals, err)
		}
		if slices.Contains(w.mock.Calls, "DeleteCRD:"+srcCluster) {
			t.Errorf("documentdb=%v: the delete was sent", documentDB)
		}
	}
}

func TestAnotherCopysPassAtAnyCallOfACNPGRestoreLosesNoRow(t *testing.T) {
	walkEveryCall(t, func(w *cnpgWorld) { w.otherCopy() },
		func(t *testing.T, w *cnpgWorld, calls []string, k int, err error) {
			where := fmt.Sprintf("pass at %d %q (answer %v)", k, calls[k-1], err)
			if w.lost != 0 {
				t.Errorf("%s: %d confirmed rows lost", where, w.lost)
				return
			}
			requireRestorable(t, w, where)
		})
}

// Lost, and nobody else has acted: what was not yet sent is not sent.
func TestALeaseLostAtAnyCallOfACNPGReplaceStopsTheRun(t *testing.T) {
	walkEveryCall(t, func(w *cnpgWorld) { w.loseLease() },
		func(t *testing.T, w *cnpgWorld, calls []string, k int, err error) {
			// The first of each in this run; a put-back has a second, stopped by the same looks.
			sent := func(name string) int { return slices.Index(calls, name) + 1 }
			where := fmt.Sprintf("lost at %d %q (answer %v)", k, calls[k-1], err)
			if k < sent("delete clusters") && w.removals != 0 {
				t.Errorf("%s: the database was removed", where)
			}
			if k > sent("delete clusters") && k < sent("apply clusters") && w.made != 0 {
				t.Errorf("%s: a database was created", where)
			}
			// The opening step looks once, then reads the cluster (two calls) and writes it.
			opening := sent("open") - 2
			if k < opening && w.cluster() != nil && w.made > 0 && !w.held() {
				t.Errorf("%s: the rebuilt database was opened", where)
			}
			if k < opening {
				if err == nil {
					t.Errorf("%s: answered as done", where)
				}
				requireRestorable(t, w, where)
			}
		})
}

func TestAPlatformThatDiesAtAnyCallOfACNPGRestoreLosesNoRow(t *testing.T) {
	walkEveryCall(t, func(w *cnpgWorld) { w.kube.dead = true },
		func(t *testing.T, w *cnpgWorld, calls []string, k int, err error) {
			requireRestorable(t, w, fmt.Sprintf("died at %d %q (answer %v)", k, calls[k-1], err))
		})
}

// A pass that stops right after its write has opened the database: the version alone refuses the delete.
func TestAnOpeningJustBeforeTheCNPGDeleteRefusesIt(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w := newCNPGWorld(t, documentDB, 3)
		opened := false
		w.atDelete(func() {
			if !opened {
				opened = true
				if err := w.a.ResumeWrites(context.Background(), w.src); err != nil {
					t.Fatal(err)
				}
			}
		})

		err := w.restore()

		if !errors.Is(err, errDatabaseNotShut) || w.removals != 0 || w.lost != 0 {
			t.Fatalf("documentdb=%v: removed %d, lost %d, answer %v", documentDB, w.removals, w.lost, err)
		}
	}
}

// writeStatus is the operator writing what it sees, which gives the cluster a new version.
func writeStatus(t *testing.T, w *cnpgWorld, n int) {
	t.Helper()
	seen := w.cluster().DeepCopy()
	if err := unstructured.SetNestedField(seen.Object, int64(n), "status", "readyInstances"); err != nil {
		t.Fatal(err)
	}
	if err := w.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, "org-src", seen); err != nil {
		t.Fatal(err)
	}
}

func TestAnOperatorWriteBeforeTheCNPGDeleteDoesNotStopTheRestore(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w := newCNPGWorld(t, documentDB, 1)
		writes := 0
		w.atDelete(func() {
			if writes++; writes == 1 {
				writeStatus(t, w, writes)
			}
		})

		if err := w.restore(); err != nil || w.removals != 1 || w.lost != 0 || !w.open() {
			t.Fatalf("documentdb=%v: removed %d, lost %d, open %v: %v", documentDB, w.removals, w.lost, w.open(), err)
		}
		if writes != 2 {
			t.Errorf("documentdb=%v: %d deletes, want the refused one and one more", documentDB, writes)
		}
	}
}

func TestACNPGClusterWrittenAtEveryLookIsNotRemoved(t *testing.T) {
	w := newCNPGWorld(t, false, 1)
	writes := 0
	w.atDelete(func() { writes++; writeStatus(t, w, writes) })

	err := w.restore()

	if err == nil || w.removals != 0 || w.lost != 0 || writes != clusterWriteAttempts {
		t.Fatalf("removed %d, lost %d, %d deletes, answer %v", w.removals, w.lost, writes, err)
	}
	if row := stopRowOf(t, w.inPlaceWorld); row.Status != string(domain.StatusActive) || !w.open() {
		t.Errorf("the untouched project is %s, open %v", row.Status, w.open())
	}
}

func TestASecondCNPGRestoreAfterALostLeaseRuns(t *testing.T) {
	w := newCNPGWorld(t, true, 3)
	w.atCall(1, w.otherCopy)
	if err := w.restore(); err == nil || w.removals != 0 {
		t.Fatalf("removed %d, answer %v", w.removals, err)
	}
	w.kube.before = nil

	if err := w.restore(); err != nil || w.removals != 1 || w.lost != 0 || !w.open() {
		t.Fatalf("removed %d, lost %d, open %v: %v", w.removals, w.lost, w.open(), err)
	}
	if calls := replaceCalls(t, func() *cnpgWorld { return newCNPGWorld(t, true, 3) }); !strings.Contains(strings.Join(calls, ","), "open") {
		t.Errorf("an undisturbed restore never opened: %v", calls)
	}
}

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1395: a run whose lease is gone removes and creates nothing, and what it removes is shut in the same step.

// callsKube runs before every call the replace makes, and can answer the opening write itself.
type callsKube struct {
	k8s.KubeClient
	mock    *k8s.MockClient
	before  func(call string)
	opening func(ctx context.Context, send func() error) error
}

func (k *callsKube) on(call string) {
	if k.before != nil {
		k.before(call)
	}
}

func (k *callsKube) GetCRD(ctx context.Context, g schema.GroupVersionResource, ns, n string) (*unstructured.Unstructured, error) {
	k.on("get " + g.Resource)
	return k.KubeClient.GetCRD(ctx, g, ns, n)
}

func (k *callsKube) CRDExists(ctx context.Context, g schema.GroupVersionResource, ns, n string) (bool, error) {
	k.on("exists " + g.Resource)
	return k.KubeClient.CRDExists(ctx, g, ns, n)
}

func (k *callsKube) UpdateCRD(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	send := func() error { return k.KubeClient.UpdateCRD(ctx, g, ns, o) }
	if g == k8s.MOCOClusterGVR && !k8s.ShutForRestore(o) && !k8s.RestoreStoppedWrites(o) && k.opening != nil {
		return k.opening(ctx, send)
	}
	k.on("update " + g.Resource)
	return send()
}

func (k *callsKube) ApplyCRD(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	k.on("apply " + g.Resource)
	return k.KubeClient.ApplyCRD(ctx, g, ns, o)
}

func (k *callsKube) DeleteCRD(ctx context.Context, g schema.GroupVersionResource, ns, n string) error {
	k.on("delete " + g.Resource)
	return k.KubeClient.DeleteCRD(ctx, g, ns, n)
}

func (k *callsKube) DeleteCRDUnchanged(ctx context.Context, g schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	k.on("delete " + g.Resource)
	return k.KubeClient.DeleteCRDUnchanged(ctx, g, ns, o)
}

func (k *callsKube) GetSecret(ctx context.Context, ns, n string) (map[string][]byte, error) {
	k.on("get secret")
	return k.KubeClient.GetSecret(ctx, ns, n)
}

func (k *callsKube) CreateSecret(ctx context.Context, ns, n string, d map[string][]byte) error {
	k.on("create secret")
	return k.KubeClient.CreateSecret(ctx, ns, n, d)
}

func (k *callsKube) GetPods(ctx context.Context, ns, l string) ([]corev1.Pod, error) {
	k.on("get pods")
	return k.KubeClient.GetPods(ctx, ns, l)
}

// realWorld is openedWorld whose database the real MySQL adapter also closes, replaces and reopens.
type realWorld struct {
	openedWorld
	kube     *callsKube
	reopened int
	made     int
	pod      *oneCopyPod
}

func (w *realWorld) StopWrites(ctx context.Context, _ *domain.DatabaseInstance) error {
	return w.lab.adapter.StopWrites(ctx, w.lab.source)
}

func (w *realWorld) ResumeWrites(ctx context.Context, _ *domain.DatabaseInstance) error {
	w.reopened++
	return w.lab.adapter.ResumeWrites(ctx, w.lab.source)
}

func (w *realWorld) ReplaceDatabase(ctx context.Context, _ *domain.DatabaseInstance, _ map[string]interface{}) error {
	w.record("replace")
	err := w.lab.adapter.ReplaceDatabase(ctx, w.lab.source, map[string]interface{}{mysqlRestorePointKey: "2026-10-11T06:00:00Z"})
	w.identify()
	return err
}

// identify gives a cluster just made the identity the API server gives it.
func (w *realWorld) identify() {
	if c := w.lab.mock.CRDs[sourceClusterKey]; c != nil && c.GetUID() == "" {
		w.made++
		c.SetUID(types.UID(fmt.Sprintf("cluster-%d", w.made)))
	}
}

func (w *realWorld) DatabaseIdentity(ctx context.Context, _ *domain.DatabaseInstance) (string, bool, error) {
	return w.lab.adapter.DatabaseIdentity(ctx, w.lab.source)
}

func newRealWorld(t *testing.T, copies ...int64) (openedLab, *realWorld) {
	t.Helper()
	o := newOpenedLab(t)
	openCluster(t, o.lab)
	markRestored(t, o.lab)
	w := &realWorld{openedWorld: o.openedWorld, pod: &oneCopyPod{closed: "1\tOFF\t0\t2\n", opened: "0\t0\n"}}
	// An only copy is closed offline, more copies read-only.
	replicas := append(copies, 1)[0]
	if replicas == 1 {
		o.lab.adapter.SetPodStreamer(w.pod)
	}
	if err := unstructured.SetNestedField(o.lab.mock.CRDs[sourceClusterKey].Object, replicas, "spec", "replicas"); err != nil {
		t.Fatal(err)
	}
	o.lab.mock.StrictCRDUpdates = true
	w.kube = &callsKube{KubeClient: o.lab.mock, mock: o.lab.mock}
	useKube(o.lab, w.kube)
	w.identify()
	return o, w
}

func (w *realWorld) run(o openedLab) error {
	return o.restorer.Restore(context.Background(), w, "proj-a", restoreAt())
}

// otherCopy is the recovery pass of another platform copy, which can take the lease this run lost.
func (w *realWorld) otherCopy(o openedLab) {
	w.loseLease()
	s := o.recovery()
	s.SetRestoreWriteResumer(w.ResumeWrites)
	s.RecoverInterruptedInPlaceRestores(context.Background())
}

func (w *realWorld) removals() int {
	n := 0
	for _, call := range w.lab.mock.Calls {
		if call == "DeleteCRD:"+sourceClusterKey {
			n++
		}
	}
	return n
}

// atCall runs do before the n-th call from the replacing step on, and says which it was.
func (w *realWorld) atCall(o openedLab, n int, do func()) *string {
	at, seen, busy := new(string), 0, false
	w.kube.before = func(call string) {
		if busy || restoreSteps(o.inPlaceWorld, "replace") == 0 {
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

// callsUpToRemoval is how many calls a replace makes up to and with the delete.
func callsUpToRemoval(t *testing.T, copies ...int64) int {
	t.Helper()
	o, w := newRealWorld(t, copies...)
	count, done := 0, false
	w.kube.before = func(call string) {
		if restoreSteps(o.inPlaceWorld, "replace") == 0 || done {
			return
		}
		count++
		done = strings.HasPrefix(call, "delete ")
	}
	if err := w.run(o); err != nil {
		t.Fatalf("an undisturbed restore: %v", err)
	}
	if !done {
		t.Fatal("the restore removed nothing")
	}
	return count
}

func TestAnotherCopysPassBeforeTheRemovalLosesNothing(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		for n := 1; n <= callsUpToRemoval(t, copies); n++ {
			t.Run(fmt.Sprintf("copies %d call %d", copies, n), func(t *testing.T) { passBeforeCall(t, copies, n) })
		}
	}
}

// passBeforeCall runs the other copy's pass before the n-th call of a replace: what it opened stays.
func passBeforeCall(t *testing.T, copies int64, n int) {
	t.Helper()
	o, w := newRealWorld(t, copies)
	at := w.atCall(o, n, func() { w.otherCopy(o) })
	err := w.run(o)
	if w.reopened == 0 {
		t.Fatalf("the pass opened nothing before %s", *at)
	}
	left := w.lab.mock.CRDs[sourceClusterKey]
	if left == nil || k8s.ShutForRestore(left) || err == nil {
		t.Fatalf("pass before %s: the database was removed or replaced, answer %v", *at, err)
	}
}

// The other copy made the database writable and died before it wrote the cluster a last time.
func TestAPassThatDiesAfterOpeningStillStopsTheRemoval(t *testing.T) {
	o, w := newRealWorld(t)
	w.atCall(o, callsUpToRemoval(t), func() {
		// It dies at the first cluster write after the database takes writes.
		before := w.kube.before
		w.kube.before = func(call string) {
			if strings.HasPrefix(call, "update ") && w.pod.sent("offline_mode = OFF") >= 0 {
				panic(errInjectedStop)
			}
		}
		defer func() { w.kube.before, _ = before, recover() }()
		w.otherCopy(o)
	})
	if err := w.run(o); err == nil || w.lab.mock.CRDs[sourceClusterKey] == nil {
		t.Fatalf("removed, answer %v", err)
	}
	if w.pod.sent("offline_mode = OFF") < 0 {
		t.Fatal("the pass never made the database writable")
	}
}

func TestARunWhoseLeaseIsGoneRemovesNothing(t *testing.T) {
	o, w := newRealWorld(t)
	w.atCall(o, 1, w.loseLease)
	err := w.run(o)
	if err == nil || w.removals() != 0 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
}

func TestAStatusWriteBeforeTheRemovalIsReadAgain(t *testing.T) {
	o, w := newRealWorld(t)
	w.atCall(o, callsUpToRemoval(t), func() {
		live, err := w.lab.mock.GetCRD(context.Background(), k8s.MOCOClusterGVR, mysqlSourceNS, w.lab.mock.CRDs[sourceClusterKey].GetName())
		if err == nil {
			err = w.lab.mock.UpdateCRD(context.Background(), k8s.MOCOClusterGVR, mysqlSourceNS, live)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	if err := w.run(o); err != nil || w.removals() != 2 {
		t.Fatalf("delete asked %d times, answer %v", w.removals(), err)
	}
}

func TestADatabaseThatIsNotShutIsNotRemoved(t *testing.T) {
	o, w := newRealWorld(t)
	ctx := watchLease(context.Background())
	if _, _, err := o.inPlaceWorld.HoldForInPlaceRestore(ctx, "proj-a"); err != nil {
		t.Fatal(err)
	}
	err := w.lab.adapter.ReplaceDatabase(o.restorer.withRunGuard(ctx, stopRowOf(t, o.inPlaceWorld)), w.lab.source,
		map[string]interface{}{mysqlRestorePointKey: "2026-10-11T06:00:00Z"})
	if !errors.Is(err, ErrDatabaseNotReplaced) || w.removals() != 0 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
}

func TestALeaseLostAfterTheRemovalCreatesAndOpensNothing(t *testing.T) {
	t.Run("before the create", func(t *testing.T) {
		if applied := loseLeaseAfterRemoval(t, "exists mysqlclusters"); applied != 0 {
			t.Fatalf("created a database %d times without the lease", applied)
		}
	})
	t.Run("before the opening", func(t *testing.T) { loseLeaseAfterRemoval(t, "apply mysqlclusters") })
}

// loseLeaseAfterRemoval drops the lease at the first such call after the delete, and says how often a
// cluster was created. Nothing is opened, and the answer does not say the restore never started.
func loseLeaseAfterRemoval(t *testing.T, at string) int {
	t.Helper()
	o, w := newRealWorld(t)
	removed, applied, opened := false, 0, 0
	w.kube.before = func(call string) {
		removed = removed || strings.HasPrefix(call, "delete ")
		if call == "apply mysqlclusters" {
			applied++
		}
		if removed && call == at {
			w.loseLease()
		}
	}
	w.kube.opening = func(_ context.Context, send func() error) error { opened++; return send() }
	err := w.run(o)
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || outcome.Public == RestoreNotStarted || opened != 0 {
		t.Fatalf("opened %d, answer %v", opened, err)
	}
	return applied
}

func TestASecondRestoreAfterALostLeaseRuns(t *testing.T) {
	o, w := newRealWorld(t)
	w.atCall(o, 1, func() { w.otherCopy(o) })
	if err := w.run(o); err == nil {
		t.Fatal("want the first run refused")
	}
	w.kube.before = nil
	if err := w.run(o); err != nil {
		t.Fatalf("the second restore: %v", err)
	}
	requireRunning(t, o)
}

func TestAnOpeningWriteRefusedForAMomentIsSentAgain(t *testing.T) {
	o, w := newRealWorld(t)
	tries := 0
	w.kube.opening = func(_ context.Context, send func() error) error {
		if tries++; tries < 3 {
			return errForbidden
		}
		return send()
	}
	if err := w.run(o); err != nil || tries != 3 {
		t.Fatalf("tries %d, answer %v", tries, err)
	}
	requireRunning(t, o)
}

// The restore says the database could not be opened, and does not promise that it starts by itself.
func TestAnOpeningWriteThatNeverLandsSaysSo(t *testing.T) {
	ways := map[string]func(ctx context.Context, send func() error) error{
		"refused": func(context.Context, func() error) error { return errForbidden },
		"hangs":   func(ctx context.Context, _ func() error) error { <-ctx.Done(); return ctx.Err() },
	}
	for name, answer := range ways {
		t.Run(name, func(t *testing.T) { saysItCouldNotOpen(t, answer) })
	}
}

func saysItCouldNotOpen(t *testing.T, answer func(ctx context.Context, send func() error) error) {
	t.Helper()
	o, w := newRealWorld(t)
	w.kube.opening = answer
	err := w.run(o)
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("answer %v", err)
	}
	row := stopRowOf(t, o.inPlaceWorld)
	for _, said := range []string{outcome.Public, row.FailureReason} {
		if !strings.Contains(said, "we could not open the database") || strings.Contains(said, "by itself") {
			t.Errorf("said %q", said)
		}
	}
	if restoreSteps(o.inPlaceWorld, "replace") != 1 || !o.shut() {
		t.Errorf("replaced %d, shut %v", restoreSteps(o.inPlaceWorld, "replace"), o.shut())
	}
}

func TestAnOpeningWriteWithoutAnAnswerIsNotSentTwice(t *testing.T) {
	o, w := newRealWorld(t)
	tries := 0
	w.kube.opening = func(_ context.Context, send func() error) error {
		tries++
		if err := send(); err != nil {
			return err
		}
		return errInjectedStop
	}
	if err := w.run(o); err != nil || tries != 1 {
		t.Fatalf("tries %d, answer %v", tries, err)
	}
	requireRunning(t, o)
}

func TestNoOpeningWriteIsSentAgainOnceTheLeaseIsGone(t *testing.T) {
	o, w := newRealWorld(t)
	tries := 0
	w.kube.opening = func(context.Context, func() error) error {
		tries++
		w.loseLease()
		return errForbidden
	}
	if err := w.run(o); err == nil || tries != 1 || restoreSteps(o.inPlaceWorld, "replace") != 1 {
		t.Fatalf("tries %d, answer %v", tries, err)
	}
}

// The platform stops between two tries: the database stays shut and nothing is put back over it.
func TestOurServerStoppingBetweenTheTriesLeavesItToBeRestoredAgain(t *testing.T) {
	o, w := newRealWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	w.kube.opening = func(context.Context, func() error) error { cancel(); return errForbidden }
	if err := o.restorer.Restore(ctx, w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want an error")
	}
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireStoppedOpen(t, o)
	w.kube.opening = nil
	if err := w.run(o); err != nil {
		t.Fatalf("a second restore: %v", err)
	}
	requireRunning(t, o)
}

func (w *realWorld) NeverOpened(ctx context.Context, _ *domain.DatabaseInstance) (bool, error) {
	return w.lab.adapter.NeverOpened(ctx, w.lab.source)
}

// The put-back is the second removal of a run, held to the same rule.
func TestTheRemovalForThePutBackNeedsTheLeaseToo(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lease lost %v", lost), func(t *testing.T) {
			o, w := newRealWorld(t)
			o.failOnce = map[string]error{"reapply-credentials": errInjectedStop}
			w.kube.before = func(call string) {
				if lost && call == "get mysqlclusters" && restoreSteps(o.inPlaceWorld, "replace") == 2 {
					w.loseLease()
				}
			}
			err := w.run(o)
			want := 2
			if lost {
				want = 1
			}
			if err == nil || w.removals() != want {
				t.Fatalf("removed %d times, answer %v", w.removals(), err)
			}
		})
	}
}

// flakyRows fails that many reads of a row.
type flakyRows struct {
	storage.InstanceStore
	fail int
}

func (s *flakyRows) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if s.fail > 0 {
		s.fail--
		return nil, errInjectedStop
	}
	return s.InstanceStore.FindByProjectID(id)
}

func TestARowThatCannotBeReadForAMomentIsReadAgain(t *testing.T) {
	o, w := newRealWorld(t)
	rows := &flakyRows{InstanceStore: o.restorer.instances}
	o.restorer.instances = rows
	o.restorer.after = func(time.Duration) <-chan time.Time {
		done := make(chan time.Time, 1)
		done <- time.Time{}
		return done
	}
	w.atCall(o, 1, func() { rows.fail = 2 })
	if err := w.run(o); err != nil || w.removals() != 1 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
}

func TestAClusterWrittenAtEveryLookIsNotRemoved(t *testing.T) {
	o, w := newRealWorld(t)
	w.kube.before = func(call string) {
		if call != "delete mysqlclusters" {
			return
		}
		live := w.lab.mock.CRDs[sourceClusterKey].DeepCopy()
		live.SetResourceVersion(live.GetResourceVersion() + "0")
		w.lab.mock.CRDs[sourceClusterKey] = live
	}
	err := w.run(o)
	if err == nil || w.removals() != clusterWriteAttempts || w.lab.mock.CRDs[sourceClusterKey] == nil {
		t.Fatalf("delete asked %d times, answer %v", w.removals(), err)
	}
}

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeSemiSync is the semi-sync state of the instances of one cluster, by pod.
type fakeSemiSync struct {
	off         map[string]bool
	connected   int
	waiting     bool
	unreachable map[string]bool
	// setFails refuses SET GLOBAL; staysOn accepts it and changes nothing.
	setFails, staysOn bool
	// onOff sees each moment a server is told to stop waiting.
	onOff func()
	sets  []string
}

func (f *fakeSemiSync) answer(pod string, cmd []string) (string, error) {
	statement := cmd[len(cmd)-1]
	if f.unreachable[pod] {
		return "", errors.New("exec: the pod is not running")
	}
	switch {
	case strings.HasPrefix(statement, "SET GLOBAL rpl_semi_sync_master_wait_no_slave"):
		return f.set(pod, strings.Contains(statement, "= OFF;"))
	case strings.Contains(statement, "rpl_semi_sync_master_wait_no_slave"):
		return fmt.Sprintf("rpl_semi_sync_master_wait_no_slave\t%s\nRpl_semi_sync_master_clients\t%d\nRpl_semi_sync_master_status\t%s\n",
			onOff(!f.off[pod]), f.connected, onOff(f.waiting)), nil
	}
	return "", nil
}

func (f *fakeSemiSync) set(pod string, off bool) (string, error) {
	if f.setFails && off {
		return "", errors.New("exec: access denied")
	}
	f.sets = append(f.sets, pod+" "+onOff(!off))
	if off && f.onOff != nil {
		f.onOff()
	}
	if !f.staysOn {
		f.off[pod] = off
	}
	if f.off[pod] {
		return "0\n", nil
	}
	return "1\n", nil
}

func onOff(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

func (f *fakeSemiSync) anyOff() bool {
	for _, off := range f.off {
		if off {
			return true
		}
	}
	return false
}

type fillingFixture struct {
	svc   *ProvisioningService
	store *storage.FileSystemStore
	mock  *k8s.MockClient
	inst  *domain.DatabaseInstance
	mysql *fakeSemiSync
}

func newFillingFixture(t *testing.T) *fillingFixture {
	t.Helper()
	svc, store, mock, inst := setupMySQLCopiesTest(t)
	return &fillingFixture{svc: svc, store: store, mock: mock, inst: inst, mysql: fakeSemiSyncOn(mock)}
}

func fakeSemiSyncOn(mock *k8s.MockClient) *fakeSemiSync {
	fake := &fakeSemiSync{off: map[string]bool{}, unreachable: map[string]bool{}}
	mock.ExecAnswerInPod = fake.answer
	return fake
}

func (f *fillingFixture) cluster() *unstructured.Unstructured {
	return f.mock.CRDs[f.inst.Namespace+"/"+k8s.MySQLClusterName(f.inst.Infra)]
}

func (f *fillingFixture) mark() k8s.CopiesMark { return k8s.CopiesMarkOf(f.cluster()) }

func (f *fillingFixture) pod(n int64) string { return k8s.MySQLPodName(f.inst.Infra, n) }

// shape leaves the cluster as a change that got that far would.
func (f *fillingFixture) shape(replicas int64, mark k8s.CopiesMark, primary int64) {
	cluster := k8s.WithCopiesMark(f.cluster(), mark)
	_ = unstructured.SetNestedField(cluster.Object, replicas, "spec", "replicas")
	_ = unstructured.SetNestedField(cluster.Object, primary, "status", "currentPrimaryIndex")
	f.mock.CRDs[f.inst.Namespace+"/"+cluster.GetName()] = cluster
}

func (f *fillingFixture) recorded(t *testing.T) int {
	t.Helper()
	inst, err := f.store.FindByProjectID(f.inst.ProjectID)
	if err != nil || inst.Copies == nil {
		t.Fatalf("read the recorded copies: %v", err)
	}
	return *inst.Copies
}

func (f *fillingFixture) tend(t *testing.T) error {
	t.Helper()
	inst, err := f.store.FindByProjectID(f.inst.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return f.svc.TendCopiesFilling(context.Background(), inst)
}

func (f *fillingFixture) grow() error {
	return f.svc.SetCopies(context.Background(), f.inst.ProjectID, 3, AcceptWritePause)
}

// failingGrowth fails the write that adds the copies, after applying it or not.
type failingGrowth struct {
	*k8s.MockClient
	applied bool
}

func (g failingGrowth) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	if replicas != 3 {
		return g.MockClient.UpdateCRD(ctx, gvr, namespace, obj)
	}
	if g.applied {
		if err := g.MockClient.UpdateCRD(ctx, gvr, namespace, obj); err != nil {
			return err
		}
	}
	return errors.New("the API server did not answer")
}

func TestGrowingMySQL_StopsTheWaitUnderAMarkBeforeAddingCopies(t *testing.T) {
	f := newFillingFixture(t)
	var replicasAtOff int64
	var markAtOff k8s.CopiesMark
	f.mysql.onOff = func() {
		replicasAtOff, markAtOff = runningMySQLCopies(t, f.mock, f.inst), f.mark()
	}
	if err := f.grow(); err != nil {
		t.Fatalf("grow: %v", err)
	}
	if replicasAtOff != 1 || markAtOff != k8s.CopiesFilling {
		t.Errorf("told to stop waiting with %d replicas and mark %q, want 1 and filling", replicasAtOff, markAtOff)
	}
	if !f.mysql.off[f.pod(0)] || f.mark() != k8s.CopiesFilling || runningMySQLCopies(t, f.mock, f.inst) != 3 {
		t.Errorf("after growing: off %v, mark %q", f.mysql.off, f.mark())
	}
}

func TestGrowingMySQL_IsRefusedWhenTheWaitCannotBeStopped(t *testing.T) {
	cases := map[string]func(*fillingFixture){
		"the statement fails":   func(f *fillingFixture) { f.mysql.setFails = true },
		"it does not read back": func(f *fillingFixture) { f.mysql.staysOn = true },
		"the mark is not saved": func(f *fillingFixture) { f.mock.UpdateCRDError = errors.New("no") },
	}
	for name, breakIt := range cases {
		f := newFillingFixture(t)
		reserver := &recordingReserver{held: planbudget.Reservation{PerCopy: planbudget.Size{CPUMilli: 500}, Copies: 1}}
		f.svc.reserver = reserver
		breakIt(f)
		// The text is the refusal alone: the cause names servers.
		if err := f.grow(); !errors.Is(err, ErrCopiesNotPrepared) || err.Error() != ErrCopiesNotPrepared.Error() {
			t.Errorf("%s: err = %v, want ErrCopiesNotPrepared", name, err)
		}
		if runningMySQLCopies(t, f.mock, f.inst) != 1 || f.recorded(t) != 1 || f.mark() != k8s.CopiesSettled || f.mysql.anyOff() {
			t.Errorf("%s: left %d replicas, %d recorded, mark %q, off %v", name,
				runningMySQLCopies(t, f.mock, f.inst), f.recorded(t), f.mark(), f.mysql.off)
		}
		if len(reserver.restored) == 0 || reserver.held.Copies != 1 {
			t.Errorf("%s: the budget was not given back: %+v, held %+v", name, reserver.restored, reserver.held)
		}
	}
}

func TestGrowingMySQL_AFailedPatchPutsTheWaitBack(t *testing.T) {
	f := newFillingFixture(t)
	f.svc.k8sClient = failingGrowth{MockClient: f.mock}
	if err := f.grow(); err == nil {
		t.Fatal("a failed patch must fail the change")
	}
	if f.recorded(t) != 1 || f.mark() != k8s.CopiesSettled || f.mysql.anyOff() {
		t.Errorf("left %d recorded, mark %q, off %v", f.recorded(t), f.mark(), f.mysql.off)
	}
}

// A write that answered an error and was applied all the same must keep the mark.
func TestGrowingMySQL_APatchThatTookKeepsFilling(t *testing.T) {
	f := newFillingFixture(t)
	f.svc.k8sClient = failingGrowth{MockClient: f.mock, applied: true}
	if err := f.grow(); err == nil {
		t.Fatal("an unanswered patch must fail the change")
	}
	if f.mark() != k8s.CopiesFilling || !f.mysql.off[f.pod(0)] {
		t.Errorf("mark %q, off %v: the copies are filling and nothing may wait for them", f.mark(), f.mysql.off)
	}
}

func TestGrowingMySQL_ACountThatCannotBeRecordedPutsTheWaitBack(t *testing.T) {
	f := newFillingFixture(t)
	f.svc.store = &copiesRecorderFailing{copiesStore: f.svc.store.(copiesStore), failFrom: 1}
	if err := f.grow(); err == nil {
		t.Fatal("an unrecorded count must fail the change")
	}
	if runningMySQLCopies(t, f.mock, f.inst) != 1 || f.mark() != k8s.CopiesSettled || f.mysql.anyOff() {
		t.Errorf("left mark %q, off %v", f.mark(), f.mysql.off)
	}
}

// Our server stopped between the mark and the copies: one copy runs.
func TestTendCopies_AChangeThatStoppedBeforeTheCopiesIsUndone(t *testing.T) {
	for name, off := range map[string]bool{"after the mark": false, "after the wait was stopped": true} {
		f := newFillingFixture(t)
		f.shape(1, k8s.CopiesFilling, 0)
		f.mysql.off[f.pod(0)] = off
		if err := f.store.UpdateCopiesIfStatus(f.inst.ProjectID, 3, f.inst.Status); err != nil {
			t.Fatal(err)
		}
		if err := f.tend(t); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f.mark() != k8s.CopiesSettled || f.mysql.anyOff() || f.recorded(t) != 1 {
			t.Errorf("%s: mark %q, off %v, recorded %d", name, f.mark(), f.mysql.off, f.recorded(t))
		}
	}
}

func TestTendCopies_WhileFilling(t *testing.T) {
	cases := []struct {
		name      string
		connected int
		waiting   bool
		off       bool
		wantOff   bool
		wantMark  k8s.CopiesMark
	}{
		{"the primary restarted, no copy yet", 0, true, false, true, k8s.CopiesFilling},
		{"no copy yet", 0, false, true, true, k8s.CopiesFilling},
		{"one copy connected", 1, true, true, true, k8s.CopiesFilling},
		{"one copy, restarted primary", 1, true, false, false, k8s.CopiesFilling},
		{"both connected, not caught up", 2, false, true, true, k8s.CopiesFilling},
		{"both connected and waiting", 2, true, true, false, k8s.CopiesSettled},
	}
	for _, c := range cases {
		f := newFillingFixture(t)
		f.shape(3, k8s.CopiesFilling, 0)
		f.mysql.connected, f.mysql.waiting, f.mysql.off[f.pod(0)] = c.connected, c.waiting, c.off
		if err := f.tend(t); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if f.mysql.off[f.pod(0)] != c.wantOff || f.mark() != c.wantMark {
			t.Errorf("%s: off %v, mark %q; want %v, %q", c.name, f.mysql.off[f.pod(0)], f.mark(), c.wantOff, c.wantMark)
		}
	}
}

func TestTendCopies_ASwitchedPrimaryLeavesNoServerNotWaiting(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesFilling, 1)
	f.mysql.waiting = true
	if err := f.tend(t); err != nil || !f.mysql.off[f.pod(1)] || f.mysql.off[f.pod(0)] {
		t.Fatalf("the new primary must stop waiting: %v, off %v", err, f.mysql.off)
	}
	// The old primary was left OFF and the switch happened between two ticks.
	f.mysql.off[f.pod(0)] = true
	f.shape(3, k8s.CopiesFilling, 2)
	f.mysql.connected = 2
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	if f.mysql.anyOff() || f.mark() != k8s.CopiesSettled {
		t.Errorf("off %v, mark %q", f.mysql.off, f.mark())
	}
}

// Once the copies were full, losing them again must make writes wait.
func TestTendCopies_AFilledDatabaseIsNeverToldToStopAgain(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesFilling, 0)
	f.mysql.connected, f.mysql.waiting, f.mysql.off[f.pod(0)] = 2, true, true
	f.mysql.unreachable[f.pod(2)] = true
	if err := f.tend(t); err == nil {
		t.Fatal("an instance that did not answer must be tried again")
	}
	if f.mark() != k8s.CopiesRestoring || f.mysql.off[f.pod(0)] {
		t.Fatalf("mark %q, off %v", f.mark(), f.mysql.off)
	}
	f.mysql.connected, f.mysql.sets = 0, nil
	delete(f.mysql.unreachable, f.pod(2))
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	if f.mysql.anyOff() || f.mark() != k8s.CopiesSettled {
		t.Errorf("off %v, mark %q, sets %v", f.mysql.off, f.mark(), f.mysql.sets)
	}
}

func TestTendCopies_AnUnmarkedDatabaseIsLeftWaiting(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesSettled, 0)
	f.mysql.waiting = true
	if err := f.tend(t); err != nil || len(f.mysql.sets) != 0 {
		t.Errorf("err %v, sets %v: a database that lost its copies goes on waiting", err, f.mysql.sets)
	}
	if projects, err := f.svc.ProjectsFillingCopies(context.Background()); err != nil || len(projects) != 0 {
		t.Errorf("listed %v, %v", projects, err)
	}
	f.shape(3, k8s.CopiesFilling, 0)
	projects, err := f.svc.ProjectsFillingCopies(context.Background())
	if err != nil || len(projects) != 1 || projects[0] != f.inst.ProjectID {
		t.Errorf("listed %v, %v, want the marked database", projects, err)
	}
}

func TestTendCopies_AnUnreachablePrimaryKeepsTheMark(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesFilling, 0)
	f.mysql.unreachable[f.pod(0)] = true
	if err := f.tend(t); err == nil || f.mark() != k8s.CopiesFilling {
		t.Errorf("err %v, mark %q", err, f.mark())
	}
}

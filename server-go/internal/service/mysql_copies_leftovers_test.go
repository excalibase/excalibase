package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The mark is what brings the next tick back: it may go only once the record, the
// plan budget and the cluster say the same number of copies.

// halfDone is the cluster at one copy with three recorded and reserved.
func halfDone(t *testing.T) (*fillingFixture, *recordingReserver) {
	t.Helper()
	f := newFillingFixture(t)
	reserver := &recordingReserver{held: planbudget.Reservation{Copies: 3}}
	f.svc.reserver = reserver
	f.shape(1, k8s.CopiesFilling, 0)
	if err := f.store.UpdateCopiesIfStatus(f.inst.ProjectID, 3, f.inst.Status); err != nil {
		t.Fatal(err)
	}
	return f, reserver
}

func (f *fillingFixture) wantSettled(t *testing.T, reserver *recordingReserver, copies int) {
	t.Helper()
	if f.mark() != k8s.CopiesSettled || f.recorded(t) != copies || reserver.held.Copies != int64(copies) || f.mysql.anyOff() {
		t.Errorf("mark %q, recorded %d, reserved %d, off %v; want settled at %d", f.mark(), f.recorded(t), reserver.held.Copies, f.mysql.off, copies)
	}
}

func TestTendCopies_KeepsTheMarkWhileTheRecordCannotBeWritten(t *testing.T) {
	f, reserver := halfDone(t)
	good := f.svc.store
	f.svc.store = &copiesRecorderFailing{copiesStore: good.(copiesStore), failFrom: 1}
	if err := f.tend(t); err == nil || f.mark() == k8s.CopiesSettled {
		t.Fatalf("err %v, mark %q: the mark must stay", err, f.mark())
	}
	f.svc.store = good
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	f.wantSettled(t, reserver, 1)
}

// restoreFailing refuses the first write of a reservation.
type restoreFailing struct {
	*recordingReserver
	failed *bool
}

func (r restoreFailing) RestoreDatabaseSize(ctx context.Context, projectID string, size planbudget.Reservation) error {
	if !*r.failed {
		*r.failed = true
		return errors.New("database down")
	}
	return r.recordingReserver.RestoreDatabaseSize(ctx, projectID, size)
}

func TestTendCopies_KeepsTheMarkWhileTheBudgetCannotBeWritten(t *testing.T) {
	f, reserver := halfDone(t)
	f.svc.reserver = restoreFailing{recordingReserver: reserver, failed: new(bool)}
	if err := f.tend(t); err == nil || f.mark() == k8s.CopiesSettled {
		t.Fatalf("err %v, mark %q: the mark must stay", err, f.mark())
	}
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	f.wantSettled(t, reserver, 1)
}

// The copies run whatever the budget would admit today: a full budget must not keep the mark for good.
func TestTendCopies_AFullBudgetDoesNotKeepTheMark(t *testing.T) {
	f := newFillingFixture(t)
	reserver := &recordingReserver{held: planbudget.Reservation{Copies: 1}, err: &planbudget.Refusal{}}
	f.svc.reserver = reserver
	f.shape(3, k8s.CopiesFilling, 0)
	f.mysql.connected, f.mysql.waiting = 2, true
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	f.wantSettled(t, reserver, 3)
}

func TestGrowingMySQL_ARefusedPatchWhoseUndoFailsKeepsTheMark(t *testing.T) {
	f := newFillingFixture(t)
	reserver := &recordingReserver{held: planbudget.Reservation{Copies: 1}}
	f.svc.reserver = reserver
	good := f.svc.store
	f.svc.store = &copiesRecorderFailing{copiesStore: good.(copiesStore), failFrom: 2}
	f.svc.k8sClient = failingGrowth{MockClient: f.mock}
	if err := f.grow(); err == nil || f.mark() == k8s.CopiesSettled {
		t.Fatalf("err %v, mark %q: 3 are recorded and 1 runs, so the mark must stay", err, f.mark())
	}
	f.svc.store, f.svc.k8sClient = good, f.mock
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	f.wantSettled(t, reserver, 1)
}

// lateGrowth does not answer the patch that adds the copies and applies it
// just before the mark would be removed.
type lateGrowth struct {
	*k8s.MockClient
	late  *func()
	reads *int
}

func (g lateGrowth) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); replicas == 3 && *g.late == nil {
		*g.late = func() { _ = g.MockClient.UpdateCRD(ctx, gvr, namespace, obj) }
		return context.DeadlineExceeded
	}
	return g.MockClient.UpdateCRD(ctx, gvr, namespace, obj)
}

func (g lateGrowth) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if *g.late != nil {
		// The first read after the patch is the tick's look, the second the one that removes the mark.
		if *g.reads++; *g.reads == 2 {
			(*g.late)()
		}
	}
	return g.MockClient.GetCRD(ctx, gvr, namespace, name)
}

func TestGrowingMySQL_APatchThatLandsLateKeepsTheMark(t *testing.T) {
	f := newFillingFixture(t)
	reserver := &recordingReserver{held: planbudget.Reservation{Copies: 1}}
	f.svc.reserver = reserver
	var late func()
	f.svc.k8sClient = lateGrowth{MockClient: f.mock, late: &late, reads: new(int)}
	if err := f.grow(); err == nil {
		t.Fatal("an unanswered patch must fail the change")
	}
	if runningMySQLCopies(t, f.mock, f.inst) != 3 || f.mark() != k8s.CopiesFilling {
		t.Fatalf("runs %d, mark %q", runningMySQLCopies(t, f.mock, f.inst), f.mark())
	}
	f.mysql.connected, f.mysql.waiting = 2, true
	if err := f.tend(t); err != nil {
		t.Fatal(err)
	}
	f.wantSettled(t, reserver, 3)
}

func TestProjectsFillingCopies_ADatabaseThatCannotBeReadDoesNotCloseTheAlert(t *testing.T) {
	f := newFillingFixture(t)
	calls := 0
	f.svc.OnCopiesOverdue(func([]string) { calls++ })
	f.mock.CRDs = nil
	if _, err := f.svc.ProjectsFillingCopies(context.Background()); err == nil || calls != 0 {
		t.Errorf("err %v, %d reports: nothing may be declared clear", err, calls)
	}
}

func TestResumingAPausedDatabaseStartsTheFillingTimeAgain(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesFilling, 0)
	f.markedSince(5 * time.Hour)
	paused := k8s.WithMySQLOffline(f.cluster(), true)
	if since, _ := k8s.CopiesMarkedSince(paused); time.Since(since) < 4*time.Hour {
		t.Errorf("pausing moved the start to %v", since)
	}
	if since, ok := k8s.CopiesMarkedSince(k8s.WithMySQLOffline(paused, false)); !ok || time.Since(since) > time.Minute {
		t.Errorf("since %v %v after resuming", since, ok)
	}
	settled := k8s.WithCopiesMark(f.cluster(), k8s.CopiesSettled)
	if _, ok := k8s.CopiesMarkedSince(k8s.WithMySQLOffline(settled, false)); ok {
		t.Error("an unmarked database got a start time")
	}
}

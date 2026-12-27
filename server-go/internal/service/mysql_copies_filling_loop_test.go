package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// tendedSignal reports each visit the reconciler's loop made.
type tendedSignal struct {
	*ProvisioningService
	done chan error
}

func (s tendedSignal) TendCopiesFilling(ctx context.Context, inst *domain.DatabaseInstance) error {
	err := s.ProvisioningService.TendCopiesFilling(ctx, inst)
	select {
	case s.done <- err:
	default:
	}
	return err
}

func TestCopiesReconciler_TheRunningLoopTendsAMarkedDatabase(t *testing.T) {
	f := newFillingFixture(t)
	f.shape(3, k8s.CopiesFilling, 0)
	f.mysql.connected, f.mysql.waiting, f.mysql.off[f.pod(0)] = 2, true, true
	tender := tendedSignal{ProvisioningService: f.svc, done: make(chan error, 1)}
	r := NewCopiesReconciler(CopiesReconcilerConfig{Instances: f.store, Kube: f.mock, CopiesOn: f.svc.PerDatabaseCopies,
		Claimer: f.svc, Filling: tender, LateEvery: 10 * time.Millisecond})
	stop := r.Start(context.Background(), copiesLeader{leads: true}, time.Hour)
	defer stop()
	select {
	case err := <-tender.done:
		if err != nil {
			t.Fatalf("tend: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop never tended the marked database")
	}
	if f.mark() != k8s.CopiesSettled || f.mysql.anyOff() {
		t.Errorf("mark %q, off %v", f.mark(), f.mysql.off)
	}
}

// The growth was applied and answered an error: the record and the plan budget follow what runs.
func TestGrowingMySQL_AnUnansweredPatchStillRecordsAndReservesThreeCopies(t *testing.T) {
	f := newFillingFixture(t)
	reserver := &recordingReserver{held: planbudget.Reservation{Copies: 1}}
	f.svc.reserver = reserver
	f.svc.k8sClient = failingGrowth{MockClient: f.mock, applied: true}
	if err := f.grow(); err == nil {
		t.Fatal("an unanswered patch must fail the change")
	}
	if f.recorded(t) != 3 || reserver.held.Copies != 3 {
		t.Errorf("recorded %d, reserved %+v, want 3 copies", f.recorded(t), reserver.held)
	}
}

// Our server stopped before the cluster grew: the plan budget is given back with the record.
func TestTendCopies_AChangeThatStoppedBeforeTheCopiesGivesTheBudgetBack(t *testing.T) {
	for name, recorded := range map[string]int{"after the count was recorded": 3, "before it": 1} {
		f := newFillingFixture(t)
		reserver := &recordingReserver{held: planbudget.Reservation{Copies: 3}}
		f.svc.reserver = reserver
		f.shape(1, k8s.CopiesFilling, 0)
		if err := f.store.UpdateCopiesIfStatus(f.inst.ProjectID, recorded, f.inst.Status); err != nil {
			t.Fatal(err)
		}
		if err := f.tend(t); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// What runs is written down, not asked for: the budget admits nothing here.
		if f.recorded(t) != 1 || len(reserver.asked) != 0 || reserver.held.Copies != 1 {
			t.Errorf("%s: recorded %d, asked %+v, reserved %+v", name, f.recorded(t), reserver.asked, reserver.held)
		}
	}
}

// markDropped loses the mark between the preparation and the patch.
type markDropped struct {
	copiesStore
	drop func()
}

func (m markDropped) UpdateCopiesIfStatus(projectID string, copies int, status string) error {
	m.drop()
	return m.copiesStore.UpdateCopiesIfStatus(projectID, copies, status)
}

func TestGrowingMySQL_ThePatchThatAddsTheCopiesCarriesTheMark(t *testing.T) {
	f := newFillingFixture(t)
	f.svc.store = markDropped{copiesStore: f.svc.store.(copiesStore), drop: func() { f.shape(1, k8s.CopiesSettled, 0) }}
	if err := f.grow(); err != nil {
		t.Fatalf("grow: %v", err)
	}
	if f.mark() != k8s.CopiesFilling {
		t.Errorf("mark %q, want filling", f.mark())
	}
}

func (f *fillingFixture) markedSince(age time.Duration) {
	annotations := f.cluster().GetAnnotations()
	annotations["excalibase.io/copies-since"] = time.Now().Add(-age).UTC().Format(time.RFC3339)
	f.cluster().SetAnnotations(annotations)
}

func TestProjectsFillingCopies_AnOldMarkIsReportedAndLoggedOnce(t *testing.T) {
	f := newFillingFixture(t)
	var reported [][]string
	f.svc.OnCopiesOverdue(func(projects []string) { reported = append(reported, projects) })
	f.shape(3, k8s.CopiesFilling, 0)
	logged := captureLog(t)
	list := func() {
		if _, err := f.svc.ProjectsFillingCopies(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	list()
	f.markedSince(3 * time.Hour)
	list()
	list()
	want := []string{f.inst.ProjectID}
	if len(reported) != 3 || len(reported[0]) != 0 || !slices.Equal(reported[1], want) || !slices.Equal(reported[2], want) {
		t.Errorf("reported %v", reported)
	}
	if got := strings.Count(logged(), "over two hours"); got != 1 {
		t.Errorf("logged %d times: %s", got, logged())
	}
	f.shape(3, k8s.CopiesSettled, 0)
	list()
	if last := reported[len(reported)-1]; len(last) != 0 {
		t.Errorf("still reported %v after the mark went", last)
	}
}

func TestClusterSettings_SayTheCopiesAreStillFilling(t *testing.T) {
	f := newFillingFixture(t)
	for mark, want := range map[k8s.CopiesMark]bool{k8s.CopiesSettled: false, k8s.CopiesFilling: true, k8s.CopiesRestoring: true} {
		f.shape(3, mark, 0)
		settings, err := f.svc.ClusterSettings(context.Background(), f.inst.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		if settings.CopiesFilling != want {
			t.Errorf("mark %q: copiesFilling %v", mark, settings.CopiesFilling)
		}
	}
}

func TestWithCopiesMark_KeepsWhenTheMarkWasFirstSet(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]any{}}
	marked := k8s.WithCopiesMark(cluster, k8s.CopiesFilling)
	first, ok := k8s.CopiesMarkedSince(marked)
	if !ok || time.Since(first) > time.Minute {
		t.Fatalf("since %v %v", first, ok)
	}
	annotations := marked.GetAnnotations()
	annotations["excalibase.io/copies-since"] = "2026-01-02T03:04:05Z"
	marked.SetAnnotations(annotations)
	again, _ := k8s.CopiesMarkedSince(k8s.WithCopiesMark(marked, k8s.CopiesRestoring))
	if again.Year() != 2026 || again.Month() != time.January {
		t.Errorf("since moved to %v", again)
	}
	if _, ok := k8s.CopiesMarkedSince(k8s.WithCopiesMark(marked, k8s.CopiesSettled)); ok {
		t.Error("a settled cluster still says since when")
	}
}

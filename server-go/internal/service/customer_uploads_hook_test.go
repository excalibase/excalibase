package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type uploadCall struct {
	project  string
	problem  UploadProblem
	breached bool
}

type recordingUploads struct {
	calls      []uploadCall
	reconciled []map[string]bool
}

func (r *recordingUploads) Reconcile(_ context.Context, _ UploadProblem, keep map[string]bool) {
	r.reconciled = append(r.reconciled, keep)
}

func (r *recordingUploads) Uploads(_ context.Context, inst *domain.DatabaseInstance, problem UploadProblem, breached bool) {
	r.calls = append(r.calls, uploadCall{inst.ProjectID, problem, breached})
}

func projectsOf(instances ...*domain.DatabaseInstance) ProjectsByNamespace {
	return func(context.Context) (map[string]*domain.DatabaseInstance, error) {
		out := map[string]*domain.DatabaseInstance{}
		for _, inst := range instances {
			out[inst.Namespace] = inst
		}
		return out, nil
	}
}

func lastCall(r *recordingUploads) (uploadCall, bool) {
	if len(r.calls) == 0 {
		return uploadCall{}, false
	}
	return r.calls[len(r.calls)-1], true
}

// EXC-1060: the project's owners hear of an upload that has failed as long as the platform's admins do,
// and no sooner: the same threshold, so a blip is never mailed to a customer.
func TestWALArchiveMonitor_TellsTheProjectAtTheSameThresholdAsTheAdmins(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l := lister(archivingCluster("p1", "False", now.Add(-29*time.Minute), false))
	monitor, _, _ := newWALMonitor(t, l, []string{"ns-p1"}, &now)
	customer := &recordingUploads{}
	monitor.SetCustomerNotices(customer, projectsOf(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns-p1"}))

	monitor.Sample(context.Background())
	if len(customer.calls) != 0 {
		t.Fatalf("told after 29 minutes: %+v", customer.calls)
	}
	now = now.Add(2 * time.Minute)
	monitor.Sample(context.Background())
	if call, _ := lastCall(customer); call != (uploadCall{"p1", UploadsFailing, true}) {
		t.Fatalf("calls %+v, want the project told uploads are failing", customer.calls)
	}
	if kept := customer.reconciled[len(customer.reconciled)-1]; !kept["ns-p1"] {
		t.Fatalf("reconciled %v while the project still fails", customer.reconciled)
	}
	l.byNamespace["ns-p1"] = []*unstructured.Unstructured{archivingCluster("p1", "True", now, false)}
	monitor.Sample(context.Background())
	if kept := customer.reconciled[len(customer.reconciled)-1]; kept["ns-p1"] {
		t.Fatalf("reconciled %v once uploads work again", customer.reconciled)
	}
}

func TestWALArchiveMonitor_AClusterWithNoProjectIsNobodysToTell(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l := lister(archivingCluster("orphan", "False", now.Add(-2*time.Hour), false))
	monitor, alerts, _ := newWALMonitor(t, l, []string{"ns-orphan"}, &now)
	customer := &recordingUploads{}
	monitor.SetCustomerNotices(customer, projectsOf())
	monitor.Sample(context.Background())
	if len(customer.calls) != 0 || len(openMetrics(alerts)) != 1 {
		t.Fatalf("calls %+v, open %v: the admins' alert stands, nobody else is told", customer.calls, openMetrics(alerts))
	}
}

// The backlog check catches the slow upload CloudNativePG calls fine.
func TestWALBacklogMonitor_TellsTheProjectWhileFilesPileUpAndWhenTheyDrain(t *testing.T) {
	cluster := backlogCluster("p1", "5Gi")
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 265}}
	monitor, _, _ := newBacklogMonitor(t, lister(cluster), exec, []string{"ns-p1"})
	customer := &recordingUploads{}
	monitor.SetCustomerNotices(customer, projectsOf(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns-p1"}))

	monitor.Sample(context.Background())
	if call, _ := lastCall(customer); call != (uploadCall{"p1", UploadsWaiting, true}) {
		t.Fatalf("calls %+v", customer.calls)
	}
	if kept := customer.reconciled[len(customer.reconciled)-1]; !kept["ns-p1"] {
		t.Fatalf("reconciled %v while files pile up", customer.reconciled)
	}
	exec.ready["p1-1"] = 2
	monitor.Sample(context.Background())
	if kept := customer.reconciled[len(customer.reconciled)-1]; kept["ns-p1"] {
		t.Fatalf("reconciled %v after the files drained", customer.reconciled)
	}
}

// A namespace the check could not read, or a database it could not ask, is neither failing nor working:
// its warning stays as it is.
func TestUploadMonitors_AnUnreadableNamespaceKeepsItsWarning(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l := lister(archivingCluster("p1", "False", now.Add(-2*time.Hour), false))
	l.errs["ns-p1"] = clusterListForbidden()
	monitor, _, _ := newWALMonitor(t, l, []string{"ns-p1"}, &now)
	customer := &recordingUploads{}
	monitor.SetCustomerNotices(customer, projectsOf(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns-p1"}))
	monitor.Sample(context.Background())
	if kept := customer.reconciled[len(customer.reconciled)-1]; !kept["ns-p1"] {
		t.Fatalf("reconciled %v: an unreadable namespace must be kept", customer.reconciled)
	}

	cluster := backlogCluster("p2", "5Gi")
	exec := &fakeExporterExec{ready: map[string]int{}, err: map[string]error{"p2-1": errors.New("exec refused")}}
	backlog, _, _ := newBacklogMonitor(t, lister(cluster), exec, []string{"ns-p2"})
	backlog.SetCustomerNotices(customer, projectsOf(&domain.DatabaseInstance{ProjectID: "p2", Namespace: "ns-p2"}))
	backlog.Sample(context.Background())
	if kept := customer.reconciled[len(customer.reconciled)-1]; !kept["ns-p2"] {
		t.Fatalf("reconciled %v: a database that could not be read must be kept", customer.reconciled)
	}
}

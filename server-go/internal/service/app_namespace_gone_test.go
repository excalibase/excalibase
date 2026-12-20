package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

var errNamespaceForbidden = errors.New(`services is forbidden: User "system:serviceaccount:excalibase-platform:provisioning-sa" cannot list resource "services" in the namespace`)

// A project whose namespace the API server confirms gone has no app left to stop: provisioning's rights went with the
// namespace, so asking it anything answers Forbidden. The stop must not ask.
func TestStopProjectWorkloads_ANamespaceConfirmedGoneHasNothingToStop(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetNamespaceProber(f.kube) // the mock has no such namespace: NotFound
	f.kube.WithdrawErr = errNamespaceForbidden
	f.kube.AppPodsGoneErr = errNamespaceForbidden

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
	if len(f.kube.WithdrawnWorkloads) != 0 {
		t.Fatalf("withdrawn %v: nothing is asked of a namespace that is gone", f.kube.WithdrawnWorkloads)
	}
}

// The paired control: the same Forbidden answers, but the namespace is not confirmed gone, keep failing the stop.
func TestStopProjectWorkloads_ANamespaceNotConfirmedGoneKeepsItsError(t *testing.T) {
	cases := map[string]func(f *lifecycleFixture){
		"the namespace exists": func(f *lifecycleFixture) { f.kube.Namespaces = map[string]bool{testDeployNamespace: true} },
		"still terminating": func(f *lifecycleFixture) {
			f.kube.Namespaces = map[string]bool{testDeployNamespace: true}
			f.kube.TerminatingNamespaces = map[string]bool{testDeployNamespace: true}
		},
		"the lookup is forbidden": func(f *lifecycleFixture) { f.kube.NamespaceExistsError = errNamespaceForbidden },
		"the lookup times out":    func(f *lifecycleFixture) { f.kube.NamespaceExistsError = context.DeadlineExceeded },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLifecycleFixture(t, apphost.StatusRunning)
			f.svc.SetNamespaceProber(f.kube)
			arrange(f)
			f.kube.WithdrawErr = errNamespaceForbidden

			err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID)
			if !errors.Is(err, errNamespaceForbidden) {
				t.Fatalf("StopProjectWorkloads = %v, want the forbidden answer kept", err)
			}
		})
	}
}

// A preview's app, or an app deleted by hand, in a namespace that is gone: its workload went with the namespace, the
// row and its secrets are all that is left to remove.
func TestDeleteApp_ANamespaceConfirmedGoneHoldsNoWorkload(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetNamespaceProber(f.kube)
	f.kube.AppDeleteErr = errNamespaceForbidden

	if err := f.svc.DeleteApp(context.Background(), f.app.ProjectID, f.app.ID, false); err != nil {
		t.Fatalf("DeleteApp: %v", err)
	}
	if got, _ := f.apps.Get(f.app.ProjectID, f.app.ID); got != nil {
		t.Error("the app row goes once there is no workload to remove")
	}
	if len(f.purger.prefixes) != 1 {
		t.Errorf("the app's secrets still go: %v", f.purger.prefixes)
	}
}

func TestDeleteApp_ANamespaceNotConfirmedGoneKeepsTheRow(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetNamespaceProber(f.kube)
	f.kube.NamespaceExistsError = errNamespaceForbidden
	f.kube.AppDeleteErr = errNamespaceForbidden

	if err := f.svc.DeleteApp(context.Background(), f.app.ProjectID, f.app.ID, false); !errors.Is(err, errNamespaceForbidden) {
		t.Fatalf("DeleteApp = %v, want the forbidden answer", err)
	}
	if f.status() != apphost.StatusDeleting {
		t.Fatalf("status %q, want DELETING kept for the retry", f.status())
	}
}

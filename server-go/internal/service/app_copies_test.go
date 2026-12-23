package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// The running number comes from the slot that serves; the deployed one from the last successful deploy.

func requireCopies(t *testing.T, copies k8s.AppCopies, err error, running, deployed int) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if copies.Running == nil || *copies.Running != running || copies.Deployed == nil || *copies.Deployed != deployed {
		t.Fatalf("copies = running %v deployed %v, want %d and %d", copies.Running, copies.Deployed, running, deployed)
	}
}

func TestAppCopies_AnAppOnItsSecondSlotIsCountedThere(t *testing.T) {
	svc, _, kube, app, _, _ := switchedApp(t, true)
	state, err := kube.AppSlotState(context.Background(), testDeployNamespace, app)
	if err != nil || state.Live != k8s.SlotGreen {
		t.Fatalf("the app serves from %q (%v), want the second slot", state.Live, err)
	}
	kube.SetAppAvailable(testDeployNamespace+"/"+k8s.AppSlotDeploymentName(app.Name, k8s.SlotGreen), 1)
	kube.SetAppAvailable(rolloutKey(app, testDeployNamespace), 0)
	deployed := app.Replicas

	// A change of the wanted number alone moves neither.
	wanted := *app
	wanted.Replicas = deployed + 1
	if err := svc.apps.Update(&wanted, wanted.Version); err != nil {
		t.Fatal(err)
	}

	copies, err := svc.AppCopies(context.Background(), app.ProjectID, app.ID)
	requireCopies(t, copies, err, 1, deployed)
}

func TestAppCopies_AnAppNeverDeployedHasNeither(t *testing.T) {
	svc, _, _ := newDeployTestService(t, sampleDeployApp())
	app := sampleDeployApp()
	copies, err := svc.AppCopies(context.Background(), app.ProjectID, app.ID)
	if err != nil || copies.Running != nil || copies.Deployed != nil {
		t.Fatalf("copies = %+v (%v)", copies, err)
	}
}

// readyRuntime answers different counts for ready and for available copies.
type readyRuntime struct{ *k8s.MockClient }

func (readyRuntime) AppReadyReplicas(context.Context, string, string) (int32, error) { return 1, nil }

func (readyRuntime) AppAvailableReplicas(context.Context, string, string) (int32, error) {
	return 3, nil
}

// Available counts every running copy, a warm standby too; ready counts those traffic reaches.
func TestAppCopies_CountsTheCopiesTrafficReaches(t *testing.T) {
	svc, _, kube, app, _, _ := switchedApp(t, true)
	svc.runtime = readyRuntime{kube}

	copies, err := svc.AppCopies(context.Background(), app.ProjectID, app.ID)

	requireCopies(t, copies, err, 1, app.Replicas)
}

func TestAppCopies_ARenameNotYetDeployedCountsTheRunningName(t *testing.T) {
	svc, _, kube, app, _, _ := switchedApp(t, true)
	kube.SetAppAvailable(testDeployNamespace+"/"+k8s.AppSlotDeploymentName(app.Name, k8s.SlotGreen), 1)
	kube.SetAppAvailable(rolloutKey(app, testDeployNamespace), 0)
	renamed := *app
	renamed.Name = "renamed"
	if err := svc.apps.Update(&renamed, renamed.Version); err != nil {
		t.Fatal(err)
	}

	copies, err := svc.AppCopies(context.Background(), app.ProjectID, app.ID)

	requireCopies(t, copies, err, 1, app.Replicas)
}

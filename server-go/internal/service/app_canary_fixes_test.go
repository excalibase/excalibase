package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// renameApp changes the app's name in the store alone, as an edit does: the cluster keeps the old name until a deploy.
func renameApp(t *testing.T, svc *AppDeployService, app *apphost.App, name string) {
	t.Helper()
	current, err := svc.lookupApp(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	current.Name = name
	if err := svc.apps.Update(current, current.Version); err != nil {
		t.Fatal(err)
	}
}

func TestCanary_ARenamedAppsCanaryIsStillEnded(t *testing.T) {
	for name, end := range map[string]func(*AppDeployService, *apphost.App, string) error{
		"abort": func(svc *AppDeployService, app *apphost.App, id string) error {
			_, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, id)
			return err
		},
		"sweep": func(svc *AppDeployService, _ *apphost.App, _ string) error {
			svc.SweepCanaries(context.Background(), time.Now().Add(time.Hour))
			return nil
		},
		"deploy": func(svc *AppDeployService, app *apphost.App, _ string) error {
			_, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app := canaryService(t, nil)
			deploy := runningCanary(t, svc, deploys, kube, app)
			renameApp(t, svc, app, "renamed")
			if err := end(svc, app, deploy.ID); err != nil {
				t.Fatal(err)
			}
			if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
				t.Error("the canary still takes traffic under the app's old name")
			}
			if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusAborted {
				t.Errorf("status %q", got)
			}
		})
	}
}

func TestCanary_ARenamedAppsCanaryIsPromotedUnderTheNameItRuns(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	renameApp(t, svc, app, "renamed")
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotGreen {
		t.Errorf("live slot %q", got)
	}
}

func TestCanary_AnAbortThatCannotReadTheCanariesRecordsNothing(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.SetSlotError("canaries", errors.New("api down"))
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); err == nil {
		t.Fatal("an abort that could not find the canary succeeded")
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q", got)
	}
}

// Whatever state the cluster is in, copies of a deploy recorded as the one that serves are never discarded.
func TestCanary_TheSlotOfADeployThatSucceededIsNeverRemoved(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	if _, err := deploys.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	svc.SweepCanaries(context.Background(), time.Now().Add(time.Hour))
	_, _ = svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if id, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !ok || id != deploy.ID {
		t.Errorf("the slot of the version that serves holds %q, %v", id, ok)
	}
}

func TestCanary_AFlipThatFailsScalesTheCanaryBack(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.SetSlotError("flip", errors.New("service update refused"))
	_, _ = svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app))
	canary := kube.CanaryOf(testDeployNamespace, app.Name)
	if canary == nil || canary.Copies != 1 {
		t.Fatalf("canary %+v, want its one copy back", canary)
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q", got)
	}
}

// abortedAtPort runs a canary whose config has the port given and aborts it.
func abortedAtPort(t *testing.T, svc *AppDeployService, deploys *fakeDeployStore, kube *k8s.MockClient, app *apphost.App, port int) {
	t.Helper()
	canary := runningCanary(t, svc, deploys, kube, app)
	deploys.mu.Lock()
	for _, d := range deploys.deploys {
		if d.ID == canary.ID {
			d.Config.Port = port
		}
	}
	deploys.mu.Unlock()
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, canary.ID); err != nil {
		t.Fatal(err)
	}
}

func TestResizeEntry_IsBasedOnTheDeployThatServes(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	abortedAtPort(t, svc, deploys, kube, app, 9999)
	serving, err := svc.servingDeploy(context.Background(), testDeployNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.recordResize(app, serving, resumeSize{tier: "PRO", replicas: 3}, "dev-1"); err != nil {
		t.Fatal(err)
	}
	recorded := newestEntry(t, deploys, app)
	if recorded.Kind != apphost.DeployKindResize || recorded.Config.Port == 9999 {
		t.Errorf("%s entry at port %d, the aborted canary's", recorded.Kind, recorded.Config.Port)
	}
}

func TestRestoreRoutes_FollowsTheDeployThatServesAfterAnAbort(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	abortedAtPort(t, svc, deploys, kube, app, 9999)
	serving, err := svc.servingDeploy(context.Background(), testDeployNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	if served := servedApp(app, serving); served.Port == 9999 {
		t.Errorf("a resume would route to port %d, the aborted version's", served.Port)
	}
}

func TestRegistryQuota_ARunningCanarysImageIsInFlight(t *testing.T) {
	if !inFlight(&apphost.Deploy{Status: apphost.DeployStatusCanary}) {
		t.Error("the quota would untag the image a running canary pulls")
	}
}

func TestCanary_NoAbortIsRecordedWhileTheAppHasNoService(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	if err := kube.CloseCanary(context.Background(), testDeployNamespace, app.Name, app.ID); err != nil {
		t.Fatal(err)
	}
	kube.SetNoService(testDeployNamespace, app.Name)
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); !errors.Is(err, ErrCanaryNotRunning) {
		t.Fatalf("abort: %v", err)
	}
	svc.SweepCanaries(context.Background(), time.Now().Add(time.Hour))
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q", got)
	}
}

func TestIsCanary_OnlyWhileTheHistorySaysSo(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, func(a *apphost.App) { a.Status = apphost.StatusRunning })
	deploy := runningCanary(t, svc, deploys, kube, app)
	if is, err := svc.IsCanary(context.Background(), deploy.ID); err != nil || !is {
		t.Fatalf("running: %v %v", is, err)
	}
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if is, err := svc.IsCanary(context.Background(), deploy.ID); err != nil || is {
		t.Fatalf("aborted: %v %v", is, err)
	}
}

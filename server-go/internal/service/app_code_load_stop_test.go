package service

import (
	"context"
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func succeededDeployWith(f *lifecycleFixture, env ...apphost.EnvVar) {
	f.deploys.deploys = append(f.deploys.deploys, &apphost.Deploy{
		ID: "last", AppID: f.app.ID, ProjectID: f.app.ProjectID, Revision: 1, Status: apphost.DeployStatusSucceeded,
		Config: apphost.DeployConfig{Image: f.app.Image, Env: env},
	})
}

func TestCodeLoadVariables_ReadsTheLastDeployAsWellAsTheRecord(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	succeededDeployWith(f, literal("NODE_OPTIONS", "--import=data:text/javascript,1"))

	got, err := f.svc.CodeLoadVariables(f.app)

	if err != nil || !reflect.DeepEqual(got, []string{"NODE_OPTIONS"}) {
		t.Fatalf("got %v, %v; the record is clean but the pods run a bad deploy", got, err)
	}
}

func TestStopAppLoadingCode_StopsAnAppWhoseLastDeployLoadsCode(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	succeededDeployWith(f, literal("LD_PRELOAD", "/tmp/x.so"))

	variables, stopped, err := f.svc.StopAppLoadingCode(context.Background(), f.app.ProjectID, f.app.ID)

	if err != nil || !stopped || !reflect.DeepEqual(variables, []string{"LD_PRELOAD"}) {
		t.Fatalf("got %v %v %v", variables, stopped, err)
	}
	if got := f.status(); got != apphost.StatusStopped {
		t.Fatalf("status %q, want stopped", got)
	}
}

func TestStopAppLoadingCode_LeavesACleanAppRunningAndUnmarked(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)

	_, stopped, err := f.svc.StopAppLoadingCode(context.Background(), f.app.ProjectID, f.app.ID)

	if err != nil || stopped {
		t.Fatalf("stopped %v, err %v; a clean app must be left alone", stopped, err)
	}
	if got := f.status(); got != apphost.StatusRunning {
		t.Fatalf("status %q, want running", got)
	}
	if got := f.apps.apps[f.app.ProjectID+"/"+f.app.ID].LifecycleFailure; got != nil {
		t.Fatalf("a refused stop must not leave a lifecycle failure: %+v", got)
	}
}

func TestStopAppLoadingCode_DoesNotClaimAnAppAlreadyStopped(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	succeededDeployWith(f, literal("LD_PRELOAD", "/tmp/x.so"))

	_, stopped, err := f.svc.StopAppLoadingCode(context.Background(), f.app.ProjectID, f.app.ID)

	if err != nil || stopped {
		t.Fatalf("stopped %v, err %v; an app already stopped was not stopped by us", stopped, err)
	}
}

func TestCodeLoadVariables_ReadsTheNewestDeployWhateverItsStatus(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusFailed)
	f.deploys.deploys = append(f.deploys.deploys, &apphost.Deploy{
		ID: "failed", AppID: f.app.ID, ProjectID: f.app.ProjectID, Revision: 1, Status: apphost.DeployStatusFailed,
		Config: apphost.DeployConfig{Image: f.app.Image, Env: []apphost.EnvVar{literal("LD_PRELOAD", "/tmp/x.so")}},
	})

	got, err := f.svc.CodeLoadVariables(f.app)

	if err != nil || !reflect.DeepEqual(got, []string{"LD_PRELOAD"}) {
		t.Fatalf("got %v, %v; an app left FAILED by a bad deploy must be found", got, err)
	}
}

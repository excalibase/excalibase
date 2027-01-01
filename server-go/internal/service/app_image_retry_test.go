package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1549: while the image is fetched again the deploy is rolling and says so; once it is over it no longer does.
func TestDeployApp_SaysThatTheImageIsBeingFetchedAgain(t *testing.T) {
	for name, outcome := range map[string]error{
		"the second fetch works": nil,
		"it fails for good":      fmt.Errorf("%w: storefront ImagePullBackOff: back-off pulling image", k8s.ErrAppRollout),
	} {
		t.Run(name, func(t *testing.T) { deployWhileFetchedAgain(t, outcome) })
	}
}

func deployWhileFetchedAgain(t *testing.T, outcome error) {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.AppRolloutFunc = func(ctx context.Context, _, _, deployID string, _ time.Duration) error {
		if saysFetchedAgain(deploys.getByID(deployID)) {
			t.Error("said before any fetch failed")
		}
		for range 2 {
			k8s.TellImageRetry(ctx, "ErrImagePull: stuck")
			if deploy := deploys.getByID(deployID); deploy.Status != apphost.DeployStatusRolling || !saysFetchedAgain(deploy) {
				t.Error("the deploy does not say that its image is being fetched again")
			}
		}
		return outcome
	}
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	deploy := deploys.getByID(returned.ID)
	if failed := deploy.Status == apphost.DeployStatusFailed; failed != (outcome != nil) {
		t.Errorf("status %q", deploy.Status)
	}
	if saysFetchedAgain(deploy) {
		t.Error("a finished deploy still says that its image is being fetched")
	}
}

func saysFetchedAgain(deploy *apphost.Deploy) bool {
	return deploy.Spec.Report != nil && deploy.Spec.Report.ImageRetry
}

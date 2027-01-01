package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func portNotice(deploy *apphost.Deploy) *apphost.PortNotice {
	if deploy.Spec.Report == nil {
		return nil
	}
	return deploy.Spec.Report.PortNotice
}

// silentRollout is a rollout in which nobody answers on port 8080; twice, since every look says it again.
func silentRollout(t *testing.T, deploys *fakeDeployStore, answers bool) func(context.Context, string, string, string, time.Duration) error {
	return func(ctx context.Context, _, _, deployID string, _ time.Duration) error {
		watch := k8s.NewPortWatch(ctx)
		for range 2 {
			watch.Settle(8080)
			deploy := deploys.getByID(deployID)
			if notice := portNotice(deploy); deploy.Status != apphost.DeployStatusRolling || notice == nil || notice.Port != 8080 ||
				!strings.Contains(notice.Message, "Its image names port 80:") {
				t.Errorf("the deploy is %s and says %+v", deploy.Status, notice)
			}
		}
		if answers {
			return nil
		}
		return watch.Explain(fmt.Errorf("%w: web did not become ready within 10m0s", k8s.ErrAppRollout))
	}
}

// EXC-1593: the running deploy says that nothing answers on the app's port, and goes on.
func TestDeployApp_SaysThatNothingAnswersOnThePort(t *testing.T) {
	const reason = "Your app did not answer on port 8080, although it was running. Its image names port 80:"
	for name, tt := range map[string]struct {
		answers        bool
		status, reason string
	}{
		"it answers later": {answers: true, status: apphost.DeployStatusSucceeded},
		"it never answers": {status: apphost.DeployStatusFailed, reason: reason},
	} {
		t.Run(name, func(t *testing.T) {
			app := sampleDeployApp()
			svc, deploys, kube := newDeployTestService(t, app)
			svc.SetImageVolumes(&fakeVolumeReader{ports: []int32{80}})
			kube.AppRolloutFunc = silentRollout(t, deploys, tt.answers)
			returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
			if err != nil {
				t.Fatal(err)
			}
			deploy := deploys.getByID(returned.ID)
			if deploy.Status != tt.status || portNotice(deploy) != nil || !strings.HasPrefix(deploy.FailureReason, tt.reason) {
				t.Errorf("status %s, notice %+v, reason %q", deploy.Status, portNotice(deploy), deploy.FailureReason)
			}
		})
	}
}

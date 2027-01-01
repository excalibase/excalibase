package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestDeployWait_ADeployEndedByAPauseIsNotCalledACanary(t *testing.T) {
	deployer := ciDeployer()
	statusesThen(deployer, apphost.DeployStatusRolling, apphost.DeployStatusAborted)
	read := deployer.getDeployFunc
	deployer.getDeployFunc = func(projectID, appID, deployID string) (*apphost.Deploy, error) {
		deploy, err := read(projectID, appID, deployID)
		if err == nil && deploy.Status == apphost.DeployStatusAborted {
			deploy.Spec.EndedBy = apphost.EndedByPause
		}
		return deploy, err
	}
	rec := ciDeployRequest(t, waitRouter(t, deployer, time.Minute), http.MethodPost, waitDeployPath+"?wait=true", ciBody, ciToken)
	message, _ := deployBody(t, rec)["error"].(string)
	if rec.Code != http.StatusConflict || !strings.Contains(message, "the app was paused") || strings.Contains(message, "canary") {
		t.Errorf("answer %d %q", rec.Code, message)
	}
}

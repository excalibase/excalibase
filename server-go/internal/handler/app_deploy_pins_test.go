package handler

import (
	"net/http"
	"testing"
)

const pipelineDeployPath = "/api/projects/" + deployHandlerProject + "/apps/app-1/deploy"

func TestStudioDeployPinsTheCurrentImage(t *testing.T) {
	deployer := ciDeployer()
	r := setupAppDeployRouter(t, deployer)
	rec := ciDeployRequest(t, r, http.MethodPost, pipelineDeployPath, "", studioCookie)
	if rec.Code != http.StatusAccepted || !deployer.deployedCurrent {
		t.Fatalf("status %d, deployedCurrent=%v", rec.Code, deployer.deployedCurrent)
	}
}

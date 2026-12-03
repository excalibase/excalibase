package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Cloudflare's tunnel edge: only the tunnel fence allows it by address.
const tunnelEdgeCIDR = "198.41.192.0/24"

// EXC-926 escaped here: a real rollout renders from the frozen config, which dropped the egress profile.
func TestDeployApp_RendersTheTunnelFenceForAnAppThatAsksForIt(t *testing.T) {
	app := sampleDeployApp()
	app.Port, app.Internal, app.Egress = 0, true, apphost.EgressCloudflareTunnel
	app.InternalPorts = []apphost.InternalPort{{Port: 2000, Protocol: apphost.ProtocolTCP}}
	svc, deploys, kube := newDeployTestService(t, app)
	var policy string
	kube.ApplyAppWorkloadFunc = func(_ context.Context, _ string, workload *k8s.AppWorkload) error {
		raw, err := json.Marshal(workload.EgressPolicy)
		if err != nil {
			return err
		}
		policy = string(raw)
		return nil
	}

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusSucceeded)
	if !strings.Contains(policy, tunnelEdgeCIDR) {
		t.Fatalf("the rendered policy is not the tunnel fence: %s", policy)
	}
}

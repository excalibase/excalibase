package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-660: the hidden app of a pull request's preview deploys the way any app does, and its workload is rendered.
func TestDeployImage_APreviewAppRunsItsImage(t *testing.T) {
	parent := sampleDeployApp()
	preview, err := apphost.NewPreviewApp(parent, "0e1df24c-1518-474a-90cb-88938933cc45", "vmkgcrkkpau5voirbieow2ddny")
	if err != nil {
		t.Fatal(err)
	}
	svc, deploys, kube := newDeployTestService(t, preview)
	svc.SetImageResolver(&stubResolver{digest: resolvedDigest})

	deploy, err := svc.DeployImage(context.Background(), preview.ProjectID, preview.ID, "ghcr.io/acme/storefront:main", ciOrigin())
	if err != nil {
		t.Fatalf("DeployImage: %v", err)
	}
	if stored := deploys.getByID(deploy.ID); stored.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status = %s (%s)", stored.Status, stored.FailureReason)
	}
	if stored := deploys.getByID(deploy.ID); stored.Spec.PreviewOf != parent.ID {
		t.Fatalf("the deploy forgot which app the preview belongs to: %q", stored.Spec.PreviewOf)
	}
	if _, ok := kube.AppWorkloads[rolloutKey(preview, testDeployNamespace)]; !ok {
		t.Fatalf("no workload for the preview app: %v", kube.AppWorkloads)
	}
}

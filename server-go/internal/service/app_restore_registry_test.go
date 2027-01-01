package service

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// goneAfterTheDeploy answers the deploy's own lookup and not the one the restore makes.
type goneAfterTheDeploy struct{ asked atomic.Int32 }

func (g *goneAfterTheDeploy) Volumes(context.Context, string, *apphost.RegistryCredential) (imagedigest.Declared, string, error) {
	if g.asked.Add(1) > 1 {
		return imagedigest.Declared{}, "", imagedigest.ErrUnavailable
	}
	return imagedigest.Declared{}, "", nil
}

// EXC-1468: the restore of the previous version asks the registry too.
func TestARestoreWhileTheRegistryIsAwayIsReportedNotHidden(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	registry := &goneAfterTheDeploy{}
	svc.SetImageVolumes(registry)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	report := reportOf(t, deploys, failed.ID)
	if registry.asked.Load() != 2 || report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackFailed ||
		!strings.Contains(report.Rollback.Detail, "the image registry did not answer") {
		t.Errorf("asked %d times, rollback %+v", registry.asked.Load(), report.Rollback)
	}
}

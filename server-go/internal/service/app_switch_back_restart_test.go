package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// afterTheWindow is a switched app whose standby window has ended and whose warm copies are stopped.
func afterTheWindow(t *testing.T) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, string, string) {
	t.Helper()
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	withOldVersion(deploys, first)
	// The window ended an hour ago, as the deploy's report says and the cluster has acted on.
	ended := time.Now().Add(-time.Hour).UTC()
	deploys.edit(second, func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = &ended })
	if retired := svc.RetireExpiredStandbys(context.Background(), time.Now().Add(2*time.Hour)); retired != 1 {
		t.Fatalf("the sweep retired %d standbys, want 1", retired)
	}
	kube.Calls = nil
	return svc, deploys, kube, app, first, second
}

func restartResult(svc *AppDeployService, app *apphost.App, target string, allow bool) (SwitchBackResult, error) {
	current, _ := svc.apps.Get(app.ProjectID, app.ID)
	return svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, target, current.Version, apphost.DeployOrigin{Actor: "dev-4", Source: apphost.DeploySourceStudio}, allow)
}

// EXC-918: after the window the switch back is refused, and with allowRestart it redeploys that version.
func TestSwitchBackRestart_AfterTheWindowItIsRefusedUnlessTheCallerAllowsARestart(t *testing.T) {
	svc, _, kube, app, first, _ := afterTheWindow(t)
	if _, err := restartResult(svc, app, first, false); !errors.Is(err, ErrSwitchBackExpired) {
		t.Fatalf("without allowRestart: %v", err)
	}
	if called(kube, "Slot:apply") || called(kube, "Slot:flip") {
		t.Fatal("a refused switch touched the cluster")
	}
}

func TestSwitchBackRestart_AllowRestartRedeploysTheOldVersionThroughTheNormalDeployPath(t *testing.T) {
	svc, deploys, kube, app, first, second := afterTheWindow(t)
	before, _ := svc.apps.Get(app.ProjectID, app.ID)
	result, err := restartResult(svc, app, first, true)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !result.Restarted || result.Moved || result.Deploy == nil {
		t.Fatalf("result %+v: want a restart that started a deploy", result)
	}
	deploy := deploys.getByID(result.Deploy.ID)
	if deploy.RedeployOf != first || deploy.Image != oldImage || deploy.Digest != "sha256:1111" {
		t.Fatalf("the new deploy is %+v: want the frozen config of %s", deploy, first)
	}
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
	if deploy.ID == second || deploy.ID == first {
		t.Fatal("the restart reused a history entry instead of making a deploy")
	}
	if !called(kube, "Slot:apply") {
		t.Error("the old version was not started in a slot: a restart is a deploy, not a flip")
	}
	after, _ := svc.apps.Get(app.ProjectID, app.ID)
	if after.Version != before.Version || after.Image != before.Image {
		t.Errorf("the restart edited the app record: %+v -> %+v", before, after)
	}
}

func TestSwitchBackRestart_ARefusalThatAStandbyCannotFixIsNotRestarted(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	if _, err := restartResult(svc, app, first, true); err != nil {
		// inside the window the switch itself works: allowRestart changes nothing
		t.Fatalf("inside the window: %v", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("allowRestart redeployed although the warm copies were there to flip to")
	}
}

func TestSwitchBackRestart_TheLimitOfSwitchesPerWindowDoesNotApplyToARedeploy(t *testing.T) {
	svc, _, _, app, first, second := switchedApp(t, true)
	targets := []string{first, second, first, second}
	for _, target := range targets {
		if _, err := switchBackResult(svc, app, target); err != nil {
			t.Fatalf("switch to %s: %v", target, err)
		}
	}
	if _, err := switchBackResult(svc, app, first); !errors.Is(err, ErrSwitchBackTooOften) {
		t.Fatalf("the fifth switch: %v", err)
	}
	result, err := restartResult(svc, app, first, true)
	if err != nil || !result.Restarted {
		t.Fatalf("a redeploy past the limit: %+v, %v", result, err)
	}
}

func TestSwitchBackRestart_AVersionWhoseShapeDiffersCanBeRedeployed(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	deploys.edit(first, func(d *apphost.Deploy) { d.Config.Port = d.Config.Port + 1 })
	if _, err := restartResult(svc, app, first, false); !errors.Is(err, ErrSwitchBackShapeDiffers) {
		t.Fatalf("without allowRestart: %v", err)
	}
	result, err := restartResult(svc, app, first, true)
	if err != nil || !result.Restarted {
		t.Fatalf("a redeploy of a version with another shape: %+v, %v", result, err)
	}
}

func TestSwitchBackRestart_AnImageTheRegistryRemovedIsAClearError(t *testing.T) {
	svc, deploys, kube, app, first, second := afterTheWindow(t)
	internal := testInternalRegistry(t)
	svc.SetInternalRegistry(internal)
	image, err := internal.Image(app.ProjectID, app.Name, sweepDigest(1))
	if err != nil {
		t.Fatal(err)
	}
	deploys.edit(first, func(d *apphost.Deploy) { d.Image, d.Config.Image, d.Digest = image, image, sweepDigest(1) })
	// The registry keeps the images of the last deploys; more than that many newer ones push this one out.
	newest := deploys.getByID(second)
	for i := 0; i < RegistryKeepDeploys+1; i++ {
		filler := *newest
		filler.ID, filler.Image, filler.Digest = fmt.Sprintf("filler-%d", i), "registry.test/other@sha256:aaaa", "sha256:aaaa"
		deploys.deploys = append(deploys.deploys, &filler)
	}
	_, err = restartResult(svc, app, first, true)
	if !errors.Is(err, ErrRollbackImageRemoved) {
		t.Fatalf("err %v: want the removed-image refusal", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("a deploy of an image that is gone was started")
	}
}

func TestSwitchBackRestart_AStaleVersionIsRefusedAndNothingStarts(t *testing.T) {
	svc, _, kube, app, first, _ := afterTheWindow(t)
	_, err := svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, first, 1, apphost.DeployOrigin{}, true)
	if !errors.Is(err, apphost.ErrAppVersionConflict) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("a restart ran on a stale read")
	}
}

func TestSwitchBackRestart_TheVersionThatServesIsNotRedeployedOverItself(t *testing.T) {
	svc, _, kube, app, _, second := afterTheWindow(t)
	if _, err := restartResult(svc, app, second, true); !errors.Is(err, ErrSwitchBackRestartRefused) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("the serving version was redeployed")
	}
}

func TestSwitchBackRestart_AnUnfinishedDeployOrTheFlagOffStillRefuse(t *testing.T) {
	svc, deploys, _, app, first, _ := afterTheWindow(t)
	svc.SetFeatureFlags(featuresWith(false))
	if _, err := restartResult(svc, app, first, true); !errors.Is(err, ErrSwitchBackOff) {
		t.Fatalf("flag off: %v", err)
	}
	svc.SetFeatureFlags(featuresWith(true))
	deploys.edit(deploys.deploys[len(deploys.deploys)-1].ID, func(d *apphost.Deploy) { d.Status = apphost.DeployStatusRolling })
	if _, err := restartResult(svc, app, first, true); !errors.Is(err, ErrSwitchBackDeployRunning) {
		t.Fatalf("a deploy still running: %v", err)
	}
}

// After a restart of X, a second restart of X would redeploy it over itself: a redeploy never bumps the app version,
// so If-Match cannot stop it.
func TestSwitchBackRestart_TheVersionJustRestartedIsNotRedeployedOverItself(t *testing.T) {
	svc, _, kube, app, first, _ := afterTheWindow(t)
	result, err := restartResult(svc, app, first, true)
	if err != nil || !result.Restarted {
		t.Fatalf("first restart: %+v, %v", result, err)
	}
	kube.Calls = nil
	_, err = restartResult(svc, app, first, true)
	if !errors.Is(err, ErrSwitchBackRestartRefused) {
		t.Fatalf("a second restart of the same version: %v", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("the version that serves was redeployed over itself")
	}
}

// Only the version the standby held can be restarted from here: any other deploy has the redeploy route.
func TestSwitchBackRestart_OnlyTheStandbyDeployOfTheServingEntryCanBeRestarted(t *testing.T) {
	svc, deploys, kube, app, first, second := afterTheWindow(t)
	other := *deploys.getByID(first)
	other.ID = "an-older-deploy"
	deploys.deploys = append([]*apphost.Deploy{&other}, deploys.deploys...)
	_, err := restartResult(svc, app, other.ID, true)
	if !errors.Is(err, ErrSwitchBackRestartRefused) {
		t.Fatalf("another deploy: %v", err)
	}
	if called(kube, "Slot:apply") {
		t.Error("a deploy that was not the standby was started")
	}
	_ = second
}

// A report that names the serving entry itself, or the deploy it redeployed, as its standby is not one to run again.
func TestSwitchBackRestart_AReportCannotMakeTheServingVersionItsOwnStandby(t *testing.T) {
	for name, pick := range map[string]func(serving *apphost.Deploy, first string) string{
		"itself":      func(serving *apphost.Deploy, _ string) string { return serving.ID },
		"what it ran": func(_ *apphost.Deploy, first string) string { return first },
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, first, second := afterTheWindow(t)
			deploys.edit(second, func(d *apphost.Deploy) {
				d.RedeployOf = first
				d.Spec.Report.Strategy.StandbyDeployID = pick(d, first)
			})
			target := pick(deploys.getByID(second), first)
			if _, err := restartResult(svc, app, target, true); !errors.Is(err, ErrSwitchBackRestartRefused) {
				t.Fatalf("err %v", err)
			}
			if called(kube, "Slot:apply") {
				t.Error("a deploy was started over the version that serves")
			}
		})
	}
}

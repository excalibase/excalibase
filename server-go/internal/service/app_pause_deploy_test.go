package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-1595: revision 1 serves, revision 2 rolls out, the app is paused and started. The history must agree with the copies.
func TestPauseAndStart_TheHistoryNamesWhatRuns(t *testing.T) {
	for name, c := range map[string]struct{ live, newest, earlier string }{
		"the new version had been applied": {live: "dep-2", newest: apphost.DeployStatusSucceeded, earlier: apphost.DeployStatusSucceeded},
		"nothing of it was applied yet":    {live: "dep-1", newest: apphost.DeployStatusAborted, earlier: apphost.DeployStatusSucceeded},
	} {
		t.Run(name, func(t *testing.T) {
			f := pausedAndStarted(t, c.live)
			for id, want := range map[string]string{"dep-1": c.earlier, "dep-2": c.newest} {
				if got := f.deploys.getByID(id).Status; got != want {
					t.Errorf("%s is %s, want %s", id, got, want)
				}
			}
		})
	}
}

func pausedAndStarted(t *testing.T, live string) *lifecycleFixture {
	t.Helper()
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.deploys.deploys = []*apphost.Deploy{pausedDeploy(f.app, 1, apphost.DeployStatusSucceeded), pausedDeploy(f.app, 2, apphost.DeployStatusRolling)}
	f.kube.SetLiveDeploy(testDeployNamespace, f.app.Name, live)

	if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.deploys.getByID("dep-2"); !got.EndedByAppPause() {
		t.Fatalf("after the pause revision 2 is %s %q", got.Status, got.Spec.EndedBy)
	}
	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	return f
}

func pausedDeploy(app *apphost.App, revision int, status string) *apphost.Deploy {
	return &apphost.Deploy{ID: map[int]string{1: "dep-1", 2: "dep-2"}[revision], AppID: app.ID, ProjectID: app.ProjectID, Revision: revision, Status: status,
		Image: app.Image, Digest: resolvedDigest, Spec: apphost.DeploySpec{AppName: app.Name, Image: app.Image}, Config: apphost.ConfigFromApp(app), Kind: apphost.DeployKindDeploy}
}

// A canary that was aborted is not deployed again by the watcher; a deploy a pause ended was never judged.
func TestAbortedImage_APauseIsNotAVerdictOnTheImage(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	deploy := pausedDeploy(f.app, 1, apphost.DeployStatusAborted)
	f.deploys.deploys = []*apphost.Deploy{deploy}
	for endedBy, want := range map[string]bool{"": true, apphost.EndedByPause: false} {
		deploy.Spec.EndedBy = endedBy
		if got, err := f.svc.abortedImage(f.app, resolvedDigest); err != nil || got != want {
			t.Errorf("ended by %q: left alone = %v, %v, want %v", endedBy, got, err, want)
		}
	}
}

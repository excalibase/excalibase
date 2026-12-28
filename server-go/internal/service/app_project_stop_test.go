package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestStopProjectWorkloads_TakesTheRoutesAwayAndStopsEveryRunningApp(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetAppRoutes(true)
	stopped := sampleDeployAppWithID("app-stopped")
	stopped.Status = apphost.StatusStopped
	created := sampleDeployAppWithID("app-created")
	created.Status = apphost.StatusCreated
	f.apps.apps[stopped.ProjectID+"/"+stopped.ID] = stopped
	f.apps.apps[created.ProjectID+"/"+created.ID] = created

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
	if !slices.Equal(f.kube.WithdrawnWorkloads, []string{testDeployNamespace}) {
		t.Fatalf("withdrawn = %v, want the project's namespace", f.kube.WithdrawnWorkloads)
	}
	if !slices.Equal(f.kube.WithdrawOptions, []k8s.WithdrawOptions{{AppRoutes: true}}) {
		t.Fatalf("withdraw options = %v, want the app routes taken away", f.kube.WithdrawOptions)
	}
	if f.status() != apphost.StatusStopped || !f.kube.AppPaused[f.key()] {
		t.Fatalf("running app: status %s paused %t, want STOPPED with no pods", f.status(), f.kube.AppPaused[f.key()])
	}
	if got := f.apps.statusOf(created.ProjectID, created.ID); got != apphost.StatusCreated {
		t.Fatalf("an app never deployed keeps its status, got %s", got)
	}
	// A first deploy still rolling out has pods though its app is not yet ACTIVE.
	if !slices.Contains(f.kube.Calls, "WaitForAppPodsGone:"+testDeployNamespace+"/"+created.ID) {
		t.Fatalf("calls %v: the stop must wait for a rolling-out app's pods too", f.kube.Calls)
	}
	withdrawAt := slices.Index(f.kube.Calls, "WithdrawProjectWorkloads:"+testDeployNamespace)
	pauseAt := slices.Index(f.kube.Calls, "PauseAppWorkload:"+f.key())
	if withdrawAt < 0 || pauseAt < withdrawAt {
		t.Fatalf("calls %v: the routes must go before the apps are waited on", f.kube.Calls)
	}
}

// An install without app hosting has no app routes, and no access to them (EXC-567).
func TestStopProjectWorkloads_WithoutAppHostingLeavesRoutesAlone(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetAppRoutes(false)

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
	if !slices.Equal(f.kube.WithdrawOptions, []k8s.WithdrawOptions{{AppRoutes: false}}) {
		t.Fatalf("withdraw options = %v, want no app routes", f.kube.WithdrawOptions)
	}
}

func TestStopProjectWorkloads_FailsWhenAnAppKeepsRunning(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.kube.AppPodsGoneErr = k8s.ErrAppPodsRemain

	err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID)
	if !errors.Is(err, k8s.ErrAppPodsRemain) {
		t.Fatalf("got %v, want ErrAppPodsRemain", err)
	}
}

func TestStopProjectWorkloads_FailsWhenTheRoutesCannotBeWithdrawn(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.kube.WithdrawErr = errors.New("api server down")

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err == nil {
		t.Fatal("a failed withdrawal must fail the stop")
	}
	if f.status() != apphost.StatusRunning {
		t.Fatalf("status = %s, nothing else may be touched", f.status())
	}
}

func TestStopProjectWorkloads_WithoutANamespaceHasNothingToStop(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.instances.(*fakestore.Instances).Items[f.app.ProjectID].Namespace = ""

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
	if len(f.kube.WithdrawnWorkloads) != 0 {
		t.Fatalf("withdrawn = %v, want nothing", f.kube.WithdrawnWorkloads)
	}
}

func TestRestartFunctionRuntime_BringsTheProjectsRuntimeBack(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)

	if err := f.svc.RestartFunctionRuntime(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("RestartFunctionRuntime: %v", err)
	}
	if !slices.Equal(f.kube.RestartedRuntimes, []string{testDeployNamespace}) {
		t.Fatalf("restarted = %v, want the project's namespace", f.kube.RestartedRuntimes)
	}
}

// A project deletion took the app's routes away; resuming it after the
// deletion was cancelled must serve it again at its URL and custom domains.
func TestResumeApp_PutsTheAppsRoutesBack(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	var synced []string
	f.svc.SetDomainSync(func(_ context.Context, namespace string, app *apphost.App) error {
		synced = append(synced, namespace+"/"+app.ID)
		return nil
	})

	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatalf("ResumeApp: %v", err)
	}
	if f.kube.RestoredRoutes[f.key()] == nil {
		t.Fatalf("restored routes = %v, want the app's route", f.kube.RestoredRoutes)
	}
	if !slices.Equal(synced, []string{f.key()}) {
		t.Fatalf("domain syncs = %v, want the app's custom domains", synced)
	}
	resumeAt := slices.Index(f.kube.Calls, "ResumeAppWorkload:"+f.key())
	routeAt := slices.Index(f.kube.Calls, "RestoreAppRoute:"+f.key())
	if resumeAt < 0 || routeAt < resumeAt {
		t.Fatalf("calls %v: the route comes back once the pods are ready", f.kube.Calls)
	}
}

func TestResumeApp_StaysResumingWhenTheRouteCannotBeRestored(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	f.kube.RestoreRouteErr = errors.New("api server down")

	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err == nil {
		t.Fatal("a resume without its route must fail")
	}
	if f.status() != apphost.StatusResuming {
		t.Fatalf("status = %s, want RESUMING for a retry", f.status())
	}
}

func TestRestartFunctionRuntime_WithoutANamespaceHasNothingToRestart(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.instances.(*fakestore.Instances).Items[f.app.ProjectID].Namespace = ""

	if err := f.svc.RestartFunctionRuntime(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("RestartFunctionRuntime: %v", err)
	}
	if len(f.kube.RestartedRuntimes) != 0 {
		t.Fatalf("restarted = %v, want nothing", f.kube.RestartedRuntimes)
	}
}

// A redeploy runs a deploy's frozen config, which may differ from the app record:
// the route that comes back is the one the latest deploy ran.
func TestResumeApp_RestoresTheRouteTheLatestDeployRan(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	cfg := apphost.ConfigFromApp(f.app)
	cfg.Internal = true
	cfg.InternalPorts = []apphost.InternalPort{{Port: 6379, Protocol: apphost.ProtocolTCP}}
	if err := f.deploys.Create(&apphost.Deploy{ID: "d1", AppID: f.app.ID, ProjectID: f.app.ProjectID,
		Config: cfg, Status: apphost.DeployStatusSucceeded, Kind: apphost.DeployKindDeploy}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatalf("ResumeApp: %v", err)
	}
	if served := f.kube.RestoredRoutes[f.key()]; served == nil || !served.Internal {
		t.Fatalf("restored %+v, want the internal service the latest deploy ran", served)
	}
}

func TestResumeApp_StaysResumingWhenTheCustomDomainsCannotBeRouted(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	f.svc.SetDomainSync(func(context.Context, string, *apphost.App) error { return errors.New("api server down") })

	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err == nil {
		t.Fatal("a resume without its custom domains must fail")
	}
	if f.status() != apphost.StatusResuming {
		t.Fatalf("status = %s, want RESUMING for a retry", f.status())
	}
}

// EXC-660: a project deleted or suspended runs no pull request previews: they are hidden apps the pause below does not list.
func TestStopProjectWorkloads_RemovesThePreviewsOfTheProjectAndStillStopsTheRest(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	removed := &fakePreviewRemover{}
	f.svc.SetPreviewRemover(removed)

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
	if !slices.Equal(removed.projectCalls, []string{f.app.ProjectID}) {
		t.Fatalf("previews removed for %v, want the project once", removed.projectCalls)
	}
	if len(f.kube.WithdrawnWorkloads) != 1 {
		t.Fatalf("withdrawn = %v: the rest of the stop must still run", f.kube.WithdrawnWorkloads)
	}
}

// A preview that stays means a container the stop did not stop, so the stop fails and is retried, not reported done.
func TestStopProjectWorkloads_APreviewThatStaysFailsTheStop(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetPreviewRemover(&fakePreviewRemover{err: errors.New("pods remain")})

	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err == nil {
		t.Fatal("a preview that stayed did not fail the stop")
	}
	if len(f.kube.WithdrawnWorkloads) != 1 {
		t.Fatalf("withdrawn = %v: a preview that stays must not keep the project's routes up", f.kube.WithdrawnWorkloads)
	}
}

func TestStopProjectWorkloads_WithoutPreviewsWiredStopsAsBefore(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("StopProjectWorkloads: %v", err)
	}
}

// stopForDeletion is what a project deletion does to the apps: it records which ran, then stops them.
func stopForDeletion(f *lifecycleFixture) error {
	ctx := context.Background()
	if err := f.svc.MarkAppsForDeletion(ctx, f.app.ProjectID); err != nil {
		return err
	}
	return f.svc.StopProjectWorkloads(ctx, f.app.ProjectID)
}

func wantStartedAgain(t *testing.T, f *lifecycleFixture) {
	t.Helper()
	if err := f.svc.ResumeAppsStoppedForDeletion(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := f.apps.statusOf(f.app.ProjectID, f.app.ID); got != apphost.StatusRunning {
		t.Errorf("the app that ran is %s, want running again", got)
	}
	if !slices.Contains(f.kube.Calls, "ResumeAppWorkload:"+f.key()) {
		t.Errorf("calls %v: its copies were not started", f.kube.Calls)
	}
}

func wantLeftStopped(t *testing.T, f *lifecycleFixture) {
	t.Helper()
	if err := f.svc.ResumeAppsStoppedForDeletion(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := f.apps.statusOf(f.app.ProjectID, f.app.ID); got != apphost.StatusStopped {
		t.Errorf("app = %s, want still paused", got)
	}
}

// EXC-1241: a deletion that is given up starts exactly the apps it stopped; one its owner had paused stays paused.
func TestAGivenUpDeletionStartsOnlyTheAppsItStopped(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	paused := sampleDeployAppWithID("app-paused-by-owner")
	paused.Status = apphost.StatusStopped
	f.apps.apps[paused.ProjectID+"/"+paused.ID] = paused
	if err := stopForDeletion(f); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// The pause sweep may stop the project a second time; the record of the first stop stands.
	if err := stopForDeletion(f); err != nil {
		t.Fatalf("stop again: %v", err)
	}

	wantStartedAgain(t, f)

	if got := f.apps.statusOf(paused.ProjectID, paused.ID); got != apphost.StatusStopped {
		t.Errorf("the app its owner paused is %s, want still paused", got)
	}
	if f.apps.apps[f.app.ProjectID+"/"+f.app.ID].StoppedByDeletion {
		t.Error("the record stays after the app was started again")
	}
}

func TestAGivenUpDeletionStartsAnAppLeftHalfPaused(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.kube.AppPodsGoneErr = k8s.ErrAppPodsRemain
	if err := stopForDeletion(f); err == nil {
		t.Fatal("want the stop to fail")
	}
	if got := f.apps.statusOf(f.app.ProjectID, f.app.ID); got != apphost.StatusPausing {
		t.Fatalf("app = %s, want left pausing", got)
	}
	f.kube.AppPodsGoneErr = nil

	wantStartedAgain(t, f)
}

// The withdrawal scales apps down before any status changes, so one that fails part way leaves stopped copies
// behind an app that still reads running.
func TestAGivenUpDeletionStartsAnAppWhoseWithdrawalFailedPartWay(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.kube.WithdrawErr = errors.New("cluster cut")
	if err := stopForDeletion(f); err == nil {
		t.Fatal("want the stop to fail")
	}
	f.kube.WithdrawErr = nil

	wantStartedAgain(t, f)
}

// A suspension or a cancel stops the workloads too: that records nothing, so no later deletion starts them.
func TestAStopThatIsNotADeletionsRecordsNothing(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	wantLeftStopped(t, f)
}

func TestTheOwnersOwnPauseOrResumeDropsTheRecord(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, apphost.StatusRunning)
	if err := stopForDeletion(f); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := f.svc.PauseApp(ctx, f.app.ProjectID, f.app.ID); err != nil {
		t.Fatalf("PauseApp: %v", err)
	}
	wantLeftStopped(t, f)

	f = newLifecycleFixture(t, apphost.StatusRunning)
	if err := stopForDeletion(f); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := f.svc.ResumeApp(ctx, f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatalf("ResumeApp: %v", err)
	}
	if f.apps.apps[f.app.ProjectID+"/"+f.app.ID].StoppedByDeletion {
		t.Error("the record stays after the owner resumed the app")
	}
}

// A scheduled deletion leaves its apps to their owner: a later one that is given up must not start them.
func TestAScheduledDeletionLeavesItsAppsToTheirOwner(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	if err := stopForDeletion(f); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := f.svc.LeaveAppsToTheirOwner(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("leave: %v", err)
	}
	wantLeftStopped(t, f)
	if !f.apps.apps[f.app.ProjectID+"/"+f.app.ID].StoppedByDeletion {
		t.Error("the record of which app ran is gone")
	}
}

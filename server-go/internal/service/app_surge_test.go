package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeSurge keeps what the service wrote, in order.
type fakeSurge struct {
	mu      sync.Mutex
	events  []string
	opened  []apphost.SurgeWindow
	closed  []string
	openErr error
	onOpen  func()
}

func (f *fakeSurge) OpenSurge(_ context.Context, window apphost.SurgeWindow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openErr != nil {
		return f.openErr
	}
	if f.onOpen != nil {
		f.onOpen()
	}
	f.opened = append(f.opened, window)
	f.events = append(f.events, "open:"+window.DeployID)
	return nil
}

func (f *fakeSurge) CloseAppSurge(_ context.Context, _, appID string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, appID)
	f.events = append(f.events, "close:"+appID)
	return nil
}

func (f *fakeSurge) snapshot() ([]apphost.SurgeWindow, []string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apphost.SurgeWindow(nil), f.opened...), append([]string(nil), f.closed...), append([]string(nil), f.events...)
}

// surgeService is a blue-green app with surge billing on and its second deploy still to come.
func surgeService(t *testing.T, on bool) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, *fakeSurge) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	recorder := &fakeSurge{}
	svc.SetSurgeRecorder(recorder)
	if on {
		svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppSurgeBilling))
	}
	return svc, deploys, kube, app, recorder
}

func TestSurge_AFlipOpensAWindowForTheWarmSetAloneForAsLongAsItIsWarm(t *testing.T) {
	svc, deploys, _, app, recorder := surgeService(t, true)
	first := deploys.deploys[0].ID
	before := time.Now()
	second := deploys.getByID(secondDeploy(t, svc, app).ID)
	opened, _, _ := recorder.snapshot()
	if len(opened) != 1 {
		t.Fatalf("windows = %+v, want one", opened)
	}
	window := opened[0]
	until := second.Spec.Report.Strategy.StandbyUntil
	if window.DeployID != second.ID || window.AppID != app.ID || window.ProjectID != app.ProjectID {
		t.Fatalf("the window belongs to %+v, want the deploy that serves (%s)", window, second.ID)
	}
	if until == nil || !window.Until.Equal(*until) {
		t.Fatalf("the window ends at %v, the report promises %v", window.Until, until)
	}
	if window.From.Before(before.Add(-time.Second)) || window.From.After(window.Until) || window.Until.Sub(window.From) != 15*time.Minute {
		t.Fatalf("the window runs %v to %v, want the standby window starting at the flip", window.From, window.Until)
	}
	// The sample app is one FREE copy: the warm set is one copy of the version that stopped serving (the first deploy).
	if window.CPUMilli <= 0 || window.MemoryBytes <= 0 {
		t.Fatalf("the warm set reserves nothing: %+v", window)
	}
	_ = first
}

func TestSurge_FlagOffRecordsNothing(t *testing.T) {
	svc, deploys, _, app, recorder := surgeService(t, false)
	if deploy := deploys.getByID(secondDeploy(t, svc, app).ID); deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
	_, _, events := recorder.snapshot()
	if len(events) != 0 {
		t.Fatalf("with the flag off the service wrote %v", events)
	}
}

func TestSurge_ARollingDeployKeepsNoWarmSetAndRecordsNone(t *testing.T) {
	svc, _, _, app, recorder := surgeService(t, true)
	svc.SetFeatureFlags(features.NewStatic(features.AppSurgeBilling)) // blue-green off: the deploy rolls
	secondDeploy(t, svc, app)
	if _, _, events := recorder.snapshot(); len(events) != 0 {
		t.Fatalf("a rolling deploy wrote %v", events)
	}
}

func TestSurge_AFlipThatFailsOpensNoWindow(t *testing.T) {
	svc, _, kube, app, recorder := surgeService(t, true)
	kube.SetSlotError("flip", errors.New("service update refused"))
	secondDeploy(t, svc, app)
	if opened, _, _ := recorder.snapshot(); len(opened) != 0 {
		t.Fatalf("a deploy that never served opened %+v", opened)
	}
}

// The next deploy writes its new version over the warm slot: that set stops there, before the new window opens.
func TestSurge_ANewDeployEndsTheWindowOfTheSetItOverwritesBeforeOpeningItsOwn(t *testing.T) {
	svc, deploys, _, app, recorder := surgeService(t, true)
	second := secondDeploy(t, svc, app)
	third := deploys.getByID(secondDeploy(t, svc, app).ID)
	opened, closed, events := recorder.snapshot()
	if len(opened) != 2 || len(closed) == 0 {
		t.Fatalf("opened %+v closed %v", opened, closed)
	}
	// Each deploy ends what its own slot write overwrites first (nothing, for the first switch), then opens its own.
	want := []string{"close:" + app.ID, "open:" + second.ID, "close:" + app.ID, "open:" + third.ID}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestSurge_APlatformThatRestartedAfterTheFlipStillOpensTheWindow(t *testing.T) {
	svc, deploys, kube, app, recorder := surgeService(t, true)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SetLiveSlot(testDeployNamespace, app.Name, k8s.SlotGreen)
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	opened, _, _ := recorder.snapshot()
	if len(opened) != 1 || opened[0].DeployID != pending.ID {
		t.Fatalf("windows = %+v", opened)
	}
}

func TestSurge_APlatformThatRestartedBeforeTheFlipOpensNone(t *testing.T) {
	svc, deploys, kube, app, recorder := surgeService(t, true)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if opened, _, _ := recorder.snapshot(); len(opened) != 0 {
		t.Fatalf("an unflipped deploy opened %+v", opened)
	}
}

// A window that could not be written must not undo a switch that moved traffic.
func TestSurge_AWindowThatCannotBeWrittenDoesNotFailTheDeploy(t *testing.T) {
	svc, deploys, _, app, recorder := surgeService(t, true)
	recorder.openErr = errors.New("database down")
	if deploy := deploys.getByID(secondDeploy(t, svc, app).ID); deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
}

func TestSurge_ASwitchBackOpensTheWindowOfTheSetItNowKeepsWarmAndTheOldOneEnds(t *testing.T) {
	svc, deploys, _, app, recorder := surgeService(t, true)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppSurgeBilling))
	first := deploys.deploys[0].ID
	second := secondDeploy(t, svc, app)
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	entry := newestEntry(t, deploys, app)
	opened, _, events := recorder.snapshot()
	if len(opened) != 2 || opened[1].DeployID != entry.ID {
		t.Fatalf("windows = %+v, want the switch's own entry %s second", opened, entry.ID)
	}
	if !opened[1].Until.Equal(*entry.Spec.Report.Strategy.StandbyUntil) {
		t.Fatalf("the window ends at %v, the switch keeps %v", opened[1].Until, entry.Spec.Report.Strategy.StandbyUntil)
	}
	if last := events[len(events)-1]; last != "open:"+entry.ID {
		t.Fatalf("events = %v", events)
	}
	_ = second
}

func TestSurge_PausingOrDeletingTheAppEndsItsWindow(t *testing.T) {
	for name, stop := range map[string]func(*lifecycleFixture) error{
		"pause": func(f *lifecycleFixture) error {
			_, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID)
			return err
		},
		"delete": func(f *lifecycleFixture) error {
			return f.svc.DeleteApp(context.Background(), f.app.ProjectID, f.app.ID, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLifecycleFixture(t, apphost.StatusRunning)
			recorder := &fakeSurge{}
			f.svc.SetSurgeRecorder(recorder)
			f.svc.SetFeatureFlags(features.NewStatic(features.AppSurgeBilling))
			if err := stop(f); err != nil {
				t.Fatal(err)
			}
			if _, closed, _ := recorder.snapshot(); len(closed) != 1 || closed[0] != f.app.ID {
				t.Fatalf("closed = %v", closed)
			}
		})
	}
}

// Billing never runs long: once the pause is asked for the window ends, even if the pods are slow to go.
func TestSurge_APauseThatLeavesPodsRunningStillEndsTheWindow(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	recorder := &fakeSurge{}
	f.svc.SetSurgeRecorder(recorder)
	f.svc.SetFeatureFlags(features.NewStatic(features.AppSurgeBilling))
	f.kube.AppPodsGoneErr = fmt.Errorf("%w after 3m: web-1", k8s.ErrAppPodsRemain)
	if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err == nil {
		t.Fatal("the pause finished with pods left")
	}
	if _, closed, _ := recorder.snapshot(); len(closed) != 1 {
		t.Fatalf("the window kept running after the pause was asked for: %v", closed)
	}
}

// A project stop pauses apps that are not RUNNING through another path; their windows end too.
func TestSurge_StoppingAProjectEndsTheWindowOfAnAppThatIsNotRunning(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	recorder := &fakeSurge{}
	f.svc.SetSurgeRecorder(recorder)
	f.svc.SetFeatureFlags(features.NewStatic(features.AppSurgeBilling))
	namespace, err := f.svc.namespaceFor(f.app.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.pauseServing(context.Background(), f.app.ProjectID, namespace, []*apphost.App{f.app}); err != nil {
		t.Fatal(err)
	}
	if _, closed, _ := recorder.snapshot(); len(closed) != 1 || closed[0] != f.app.ID {
		t.Fatalf("closed = %v", closed)
	}
}

// Traffic moved and only the route failed: the old copies still run to their stop time, so they are billed.
func TestSurge_AFlipWhoseRouteWasNotWrittenStillBillsTheWarmCopies(t *testing.T) {
	svc, deploys, kube, app, recorder := surgeService(t, true)
	kube.SetSlotError("flip-route-once", errors.New("ingress refused"))
	kube.SetSlotError("flip-then", errors.New("policy refused"))
	second := deploys.getByID(secondDeploy(t, svc, app).ID)
	if second.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", second.Status)
	}
	opened, _, _ := recorder.snapshot()
	if len(opened) != 1 || opened[0].DeployID != second.ID || opened[0].Until.Sub(opened[0].From) != 15*time.Minute {
		t.Fatalf("windows = %+v, want the 15 minute standby of the new version", opened)
	}
}

// The next deploy closes the app's window while holding the lease, so the window must be written before the lease goes.
func TestSurge_TheWindowIsWrittenWhileTheLeaseIsHeld(t *testing.T) {
	svc, _, _, app, recorder := surgeService(t, true)
	var leaseFree error
	recorder.onOpen = func() {
		release, err := svc.holdAppForDeploy(context.Background(), app.ProjectID, app.ID)
		leaseFree = err
		if err == nil {
			release()
		}
	}
	secondDeploy(t, svc, app)
	if leaseFree == nil {
		t.Fatal("the window was written after the lease was released: the next deploy could close it first")
	}
}

// The warm set is every copy the version that stopped serving ran, not one.
func TestSurge_TheWindowReservesEveryCopyOfTheWarmSet(t *testing.T) {
	size := func(replicas int) apphost.SurgeWindow {
		svc, deploys, _, app, recorder := surgeService(t, true)
		deploys.deploys[0].Config.Replicas = replicas
		secondDeploy(t, svc, app)
		opened, _, _ := recorder.snapshot()
		if len(opened) != 1 {
			t.Fatalf("replicas %d: windows = %+v", replicas, opened)
		}
		return opened[0]
	}
	one, three := size(1), size(3)
	if three.CPUMilli != 3*one.CPUMilli || three.MemoryBytes != 3*one.MemoryBytes {
		t.Fatalf("three copies reserve %+v, one copy %+v", three, one)
	}
}

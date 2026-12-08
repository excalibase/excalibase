package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// billedCanary is a canary app on an install that burns credit and bills surge windows.
func billedCanary(t *testing.T) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, *fakeSurge) {
	t.Helper()
	svc, deploys, kube, app := canaryService(t, func(a *apphost.App) { a.Status = apphost.StatusRunning })
	recorder := &fakeSurge{}
	svc.SetSurgeRecorder(recorder)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppCanary, features.CreditBurn, features.AppSurgeBilling))
	return svc, deploys, kube, app, recorder
}

func lastWindow(t *testing.T, recorder *fakeSurge) apphost.SurgeWindow {
	t.Helper()
	opened, _, _ := recorder.snapshot()
	if len(opened) == 0 {
		t.Fatal("no window was opened")
	}
	return opened[len(opened)-1]
}

func wantCopies(t *testing.T, window apphost.SurgeWindow, deploy *apphost.Deploy, copies int) {
	t.Helper()
	size, err := planbudget.ReservedCopies(deploy.Config.Tier, copies)
	if err != nil {
		t.Fatal(err)
	}
	if window.CPUMilli != size.CPUMilli || window.MemoryBytes != size.MemoryBytes {
		t.Errorf("window bills %dm/%dB, want %d copies (%dm/%dB)", window.CPUMilli, window.MemoryBytes, copies, size.CPUMilli, size.MemoryBytes)
	}
}

// ended reports whether the last thing written for the app was the end of its window.
func ended(recorder *fakeSurge, app *apphost.App) bool {
	_, _, events := recorder.snapshot()
	return len(events) > 0 && events[len(events)-1] == "close:"+app.ID
}

func TestCanaryBilling_ItsCopiesAreBilledUntilItsHoldEnds(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	window := lastWindow(t, recorder)
	wantCopies(t, window, deploy, 1)
	if until := deploy.Spec.Report.Strategy.CanaryUntil; !window.Until.Equal(*until) {
		t.Errorf("billed until %v, the hold ends %v", window.Until, until)
	}
}

func TestCanaryBilling_EveryEndOfTheCanaryEndsIt(t *testing.T) {
	for name, stop := range map[string]func(*AppDeployService, *apphost.App, string) error{
		"abort": func(svc *AppDeployService, app *apphost.App, id string) error {
			_, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, id)
			return err
		},
		"abort of one the cluster lost": func(svc *AppDeployService, app *apphost.App, id string) error {
			if err := svc.runtime.(CanaryRuntime).CloseCanary(context.Background(), testDeployNamespace, app.Name, app.ID); err != nil {
				return err
			}
			_, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, id)
			return err
		},
		"hold": func(svc *AppDeployService, _ *apphost.App, _ string) error {
			svc.SweepCanaries(context.Background(), time.Now().Add(time.Hour))
			return nil
		},
		"pause": func(svc *AppDeployService, app *apphost.App, _ string) error {
			_, err := svc.PauseApp(context.Background(), app.ProjectID, app.ID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, recorder := billedCanary(t)
			deploy := runningCanary(t, svc, deploys, kube, app)
			if err := stop(svc, app, deploy.ID); err != nil {
				t.Fatal(err)
			}
			if !ended(recorder, app) {
				t.Errorf("the canary is billed on: %v", recorder.events)
			}
		})
	}
}

func TestCanaryBilling_APlainDeployOverACanaryEndsItsWindow(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	runningCanary(t, svc, deploys, kube, app)
	svc.SetFeatureFlags(features.NewStatic(features.CreditBurn, features.AppSurgeBilling)) // the next deploy rolls
	secondDeploy(t, svc, app)
	if !ended(recorder, app) {
		t.Errorf("the replaced canary is billed on: %v", recorder.events)
	}
}

func TestCanaryBilling_APromoteBillsTheFullSetThenTheWarmOne(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	opened, _, _ := recorder.snapshot()
	if len(opened) != 3 {
		t.Fatalf("windows %+v, want the canary, its growth and the warm set", opened)
	}
	wantCopies(t, opened[1], deploy, 3)
	warm := opened[2]
	if warm.DeployID != deploy.ID || !warm.Until.Equal(*deploys.getByID(deploy.ID).Spec.Report.Strategy.StandbyUntil) {
		t.Errorf("warm window %+v", warm)
	}
	keys := map[string]bool{}
	for _, window := range opened {
		keys[window.DeployID] = true
	}
	if len(keys) != 3 {
		t.Errorf("windows share a key, so the store would drop one: %v", keys)
	}
}

func TestCanaryBilling_APromoteThatEndsBillsTheCanaryAgain(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.SetSlotError("flip", errors.New("refused"))
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, lastWindow(t, recorder), deploy, 1)
	if ended(recorder, app) {
		t.Error("a canary that still runs is not billed")
	}
}

func TestCanaryBilling_NoCanaryUnderCreditBurnWithoutSurgeBilling(t *testing.T) {
	for name, set := range map[string]func(*AppDeployService){
		"flag off": func(svc *AppDeployService) {
			svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppCanary, features.CreditBurn))
		},
		"nowhere to record": func(svc *AppDeployService) { svc.SetSurgeRecorder(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, _ := billedCanary(t)
			set(svc)
			deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
			if kube.CanaryOf(testDeployNamespace, app.Name) != nil || deploy.Spec.Report.Strategy.Unavailable != apphost.UnavailableCanaryUnbilled {
				t.Errorf("report %+v", deploy.Spec.Report.Strategy)
			}
		})
	}
}

func failFinishes(deploys *fakeDeployStore, err error) {
	deploys.mu.Lock()
	defer deploys.mu.Unlock()
	deploys.finishCanaryErr = err
}

// The store drops a window recorded under a key it already holds, even one that was closed.
func TestCanaryBilling_APromoteRecordedLateBillsTheWholeStandby(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	renameApp(t, svc, app, "renamed")
	failFinishes(deploys, errors.New("db down"))
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	failFinishes(deploys, nil)
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSucceeded {
		t.Fatalf("status %q", got)
	}
	opened, _, _ := recorder.snapshot()
	keys := map[string]bool{}
	for _, window := range opened {
		if keys[window.DeployID] {
			t.Errorf("window %q recorded twice: %+v", window.DeployID, opened)
		}
		keys[window.DeployID] = true
	}
	if ended(recorder, app) || !lastWindow(t, recorder).Until.After(time.Now()) {
		t.Errorf("the warm copies run unbilled: %v", recorder.events)
	}
	if len(opened) != 4 {
		t.Errorf("windows %+v, want the canary, its growth, the warm set and the rest of its standby", opened)
	}
}

// A refused scale-up grew nothing, so nothing more is billed although the scale back is refused too.
func TestCanaryBilling_ACanaryThatNeverGrewIsBilledAtItsOwnCount(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.SetSlotError("canary-scale", errors.New("refused"))
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, lastWindow(t, recorder), deploy, 1)
}

func TestCanaryBilling_ACanaryThatCannotBeScaledBackIsBilledInFull(t *testing.T) {
	for name, fail := range map[string]func(*k8s.MockClient){
		"the scale is refused": func(kube *k8s.MockClient) { kube.SetSlotError("canary-scale", errors.New("refused")) },
		"it cannot be read":    func(kube *k8s.MockClient) { kube.SetSlotError("state", errors.New("away")) },
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, recorder := billedCanary(t)
			deploy := runningCanary(t, svc, deploys, kube, app)
			kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
				fail(kube)
				kube.SetSlotError("flip", errors.New("refused"))
				svc.timeout = -2 * preparedSlotGrace // the promote's time is up, so an unread canary ends it
				return nil
			}
			if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
				t.Fatal(err)
			}
			if got := deploys.getByID(deploy.ID); promoting(got) {
				t.Fatalf("report %+v, want the promote ended", got.Spec.Report.Strategy)
			}
			wantCopies(t, lastWindow(t, recorder), deploy, 3)
			if until := deploys.getByID(deploy.ID).Spec.Report.Strategy.CanaryUntil; !lastWindow(t, recorder).Until.Equal(*until) {
				t.Errorf("billed until %v, the canary runs until %v", lastWindow(t, recorder).Until, until)
			}
		})
	}
}

// lostPromote is a promote whose process is gone and whose time is up, on a cluster that cannot be read: the sweep ends it.
func lostPromote(t *testing.T, svc *AppDeployService, deploys *fakeDeployStore, kube *k8s.MockClient, deployID string) {
	t.Helper()
	deploy := deploys.getByID(deployID)
	strategy := strategyOf(deploy)
	long := time.Now().Add(-24 * time.Hour)
	strategy.PromoteAt = &long
	if err := deploys.UpdateReport(deployID, reportWithStrategy(deploy, strategy)); err != nil {
		t.Fatal(err)
	}
	svc.promotes.Clear()
	svc.async = func(f func()) { f() }
	kube.SetSlotError("state", errors.New("away"))
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deployID); promoting(got) {
		t.Fatalf("report %+v, want the promote ended", got.Spec.Report.Strategy)
	}
}

func TestCanaryBilling_ALostPromoteIsBilledForWhatItGrew(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*AppDeployService, *k8s.MockClient)
		copies  int
	}{
		"never started": {func(svc *AppDeployService, _ *k8s.MockClient) { svc.async = func(func()) {} }, 1},
		"grown, then unreadable": {func(_ *AppDeployService, kube *k8s.MockClient) {
			kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
				kube.SetSlotError("state", errors.New("away"))
				return nil
			}
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, recorder := billedCanary(t)
			deploy := runningCanary(t, svc, deploys, kube, app)
			tc.prepare(svc, kube)
			if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
				t.Fatal(err)
			}
			lostPromote(t, svc, deploys, kube, deploy.ID)
			wantCopies(t, lastWindow(t, recorder), deploy, tc.copies)
			if until := deploys.getByID(deploy.ID).Spec.Report.Strategy.CanaryUntil; !lastWindow(t, recorder).Until.Equal(*until) {
				t.Errorf("billed until %v, the canary runs until %v", lastWindow(t, recorder).Until, until)
			}
		})
	}
}

// The scale went through but could not be recorded, so an end that cannot read the canary charges for its own count.
func TestCanaryBilling_GrowthThatWasNotRecordedIsNotAssumed(t *testing.T) {
	svc, deploys, kube, app, recorder := billedCanary(t)
	deploy := runningCanary(t, svc, deploys, kube, app)
	svc.runtime = &reportFailsAfterScale{MockClient: kube, deploys: deploys}
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		failReports(deploys, nil)
		kube.SetSlotError("state", errors.New("away"))
		return nil
	}
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, lastWindow(t, recorder), deploy, 3)
	lostPromote(t, svc, deploys, kube, deploy.ID)
	wantCopies(t, lastWindow(t, recorder), deploy, 1)
}

type reportFailsAfterScale struct {
	*k8s.MockClient
	deploys *fakeDeployStore
}

func (r *reportFailsAfterScale) ScaleCanary(ctx context.Context, namespace, appName, appID string, scale k8s.CanaryScale) error {
	defer failReports(r.deploys, errors.New("db down"))
	return r.MockClient.ScaleCanary(ctx, namespace, appName, appID, scale)
}

func failReports(deploys *fakeDeployStore, err error) {
	deploys.mu.Lock()
	defer deploys.mu.Unlock()
	deploys.reportErr = err
}

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// switchedApp is an app that deployed blue-green once more, so green serves and the first deploy's copies
// stay warm in blue. It returns the first deploy's id (the standby) and the second's (the live one).
func switchedApp(t *testing.T, flagOn bool) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, string, string) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, flagOn, nil)
	first := deploys.deploys[0].ID
	svc.SetFeatureFlags(featuresWith(true))
	second := secondDeploy(t, svc, app)
	svc.SetFeatureFlags(featuresWith(flagOn))
	kube.Calls = nil
	return svc, deploys, kube, app, first, second.ID
}

func featuresWith(on bool) features.Flags {
	if on {
		return features.NewStatic(features.AppBlueGreen)
	}
	return features.NewStatic()
}

func switchBack(svc *AppDeployService, app *apphost.App, target string) (*apphost.Deploy, error) {
	result, err := switchBackResult(svc, app, target)
	return result.Deploy, err
}

// switchBackResult sends the version the app record holds now, as a client that just read the app does.
func switchBackResult(svc *AppDeployService, app *apphost.App, target string) (SwitchBackResult, error) {
	current, err := svc.apps.Get(app.ProjectID, app.ID)
	if err != nil || current == nil {
		return SwitchBackResult{}, fmt.Errorf("read the app: %v", err)
	}
	return svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, target, current.Version, apphost.DeployOrigin{Actor: "dev-3", Source: apphost.DeploySourceStudio}, false)
}

const oldImage = "registry.test/storefront@sha256:1111111111111111111111111111111111111111111111111111111111111111"

// withOldVersion gives the first deploy an image of its own, so what serves can be told from what served.
func withOldVersion(deploys *fakeDeployStore, first string) {
	deploys.edit(first, func(d *apphost.Deploy) { d.Image, d.Config.Image, d.Digest = oldImage, oldImage, "sha256:1111" })
}

func newestEntry(t *testing.T, deploys *fakeDeployStore, app *apphost.App) *apphost.Deploy {
	t.Helper()
	latest, err := deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil || latest == nil {
		t.Fatalf("no history: %v", err)
	}
	return latest
}

func TestSwitchBack_SendsTrafficBackToTheWarmCopiesAndRecordsTheVersionThatServes(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	withOldVersion(deploys, first)
	window := *deploys.getByID(second).Spec.Report.Strategy.StandbyUntil
	got, err := switchBack(svc, app, first)
	if err != nil {
		t.Fatal(err)
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotBlue {
		t.Fatalf("live slot %q, want blue", live)
	}
	if until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen); !until.Equal(window) {
		t.Errorf("the slot that stopped serving stays warm until %v, want the deploy's own window %v", until, window)
	}
	if !kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the slot that serves again kept a stop time")
	}
	if called(kube, "Slot:apply") || called(kube, "ApplyAppWorkload:") {
		t.Errorf("a switch back must only flip: %v", kube.Calls)
	}
	if got.ID == first || got.ID == second || got.ID != newestEntry(t, deploys, app).ID {
		t.Fatalf("answered %q: the switch is a new, newest entry of its own", got.ID)
	}
	wantEntry(t, got, first, second, window)
	if retired := deploys.getByID(second).Spec.Report.Strategy; retired.Phase != apphost.PhaseRetired {
		t.Errorf("the deploy that stopped serving says %q", retired.Phase)
	}
}

func wantEntry(t *testing.T, entry *apphost.Deploy, first, second string, window time.Time) {
	t.Helper()
	strategy := entry.Spec.Report.Strategy
	if entry.Status != apphost.DeployStatusSucceeded || entry.Kind != apphost.DeployKindDeploy || entry.RedeployOf != first ||
		entry.Image != oldImage || entry.Config.Image != oldImage || entry.Digest != "sha256:1111" ||
		entry.CreatedBy != "dev-3" || entry.Source != apphost.DeploySourceStudio || entry.FinishedAt == nil {
		t.Errorf("entry %+v", entry)
	}
	if strategy.Phase != apphost.PhaseStandby || strategy.StandbyDeployID != second || strategy.SwitchedBackAt == nil ||
		strategy.StandbyUntil == nil || !strategy.StandbyUntil.Equal(window) {
		t.Errorf("entry's strategy report %+v, want standby of %s until %v", strategy, second, window)
	}
}

func TestSwitchBack_NeverExtendsTheWindowHoweverOftenItSwitches(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	window := *deploys.getByID(second).Spec.Report.Strategy.StandbyUntil
	for i, target := range []string{first, second, first, second} {
		entry, err := switchBack(svc, app, target)
		if err != nil {
			t.Fatalf("switch %d: %v", i, err)
		}
		if got := entry.Spec.Report.Strategy.StandbyUntil; got == nil || !got.Equal(window) {
			t.Fatalf("switch %d: window %v, want the first deploy's %v", i, got, window)
		}
		for _, slot := range []k8s.AppSlot{k8s.SlotBlue, k8s.SlotGreen} {
			if until := kube.StandbyUntil(testDeployNamespace, app.Name, slot); !until.IsZero() && !until.Equal(window) {
				t.Fatalf("switch %d: slot %s warm until %v, want %v", i, slot, until, window)
			}
		}
	}
}

func TestSwitchBack_EveryReaderOfTheServingDeployFollowsTheSwitch(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	withOldVersion(deploys, first)
	entry, err := switchBack(svc, app, first)
	if err != nil {
		t.Fatal(err)
	}
	if previous, _ := svc.previousDeploy(&apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID, ID: "next", Revision: entry.Revision + 1}); previous == nil || previous.Config.Image != oldImage {
		t.Errorf("a deploy that fails after the switch must restore %s, not %+v", oldImage, previous)
	}
	if served, ok := svc.servedDeploy(app); !ok || served.Config.Image != oldImage {
		t.Errorf("free limits read %+v", served)
	}
	keep := map[string]bool{}
	if err := keepAppImages(keep, deploys, app); err != nil || !keep["sha256:1111111111111111111111111111111111111111111111111111111111111111"] {
		t.Errorf("the registry sweep would remove the image that serves: %v %v", keep, err)
	}
	if running, _ := deploys.GetLastSucceeded(app.ProjectID, app.ID); running.ID != entry.ID {
		t.Errorf("last succeeded %q, want the switch %q", running.ID, entry.ID)
	}
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	if stored.Image != oldImage {
		t.Errorf("the app record holds %q, want the version that serves, %q", stored.Image, oldImage)
	}
}

func TestSwitchBack_AStaleVersionIsRefusedBeforeTrafficMoves(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	_, err := svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, first, 1, apphost.DeployOrigin{}, false)
	if !errors.Is(err, apphost.ErrAppVersionConflict) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved on a stale read")
	}
}

func TestSwitchBack_ARouteThatStaysStaleStillRecordsTheSwitchAndARetryConverges(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	kube.SetSlotError("flip-route", errors.New("ingress refused"))
	result, err := switchBackResult(svc, app, first)
	if !errors.Is(err, ErrSwitchBackRouteNotWritten) {
		t.Fatalf("err %v", err)
	}
	if !result.Moved || result.Deploy == nil || result.Deploy.RedeployOf != first {
		t.Fatalf("traffic moved, so the switch is recorded and reported: %+v", result)
	}
	if newestEntry(t, deploys, app).ID != result.Deploy.ID {
		t.Error("the switch is not in the history")
	}
	kube.SetSlotError("flip-route", nil)
	again, err := switchBackResult(svc, app, first)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if again.Moved || again.Deploy.ID != result.Deploy.ID {
		t.Errorf("the retry answered %+v: it must find the switch done, not make another", again)
	}
	if n := len(deploys.deploys); n != 3 {
		t.Errorf("%d history entries after a retry, want 3", n)
	}
	if forward, err := switchBack(svc, app, second); err != nil || forward.RedeployOf != second {
		t.Errorf("forward after the retry: %+v %v", forward, err)
	}
}

func TestSwitchBack_ACallThatDiedBeforeRecordingIsFinishedByTheNext(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	withOldVersion(deploys, first)
	window := *deploys.getByID(second).Spec.Report.Strategy.StandbyUntil
	deploys.switchErr = errors.New("database down")
	if _, err := switchBack(svc, app, first); err == nil {
		t.Fatal("a switch that could not be recorded said it worked")
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotBlue {
		t.Fatalf("live %q: traffic moved before the record failed", live)
	}
	deploys.switchErr = nil
	result, err := switchBackResult(svc, app, first)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !result.Moved {
		t.Error("the retry recorded the switch, which is a change")
	}
	wantEntry(t, result.Deploy, first, second, window)
	if len(deploys.deploys) != 3 {
		t.Errorf("%d entries, want 3", len(deploys.deploys))
	}
}

func TestSwitchBack_ARepeatAfterSuccessNeverWritesTheAppEvenWhenPinned(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	withOldVersion(deploys, first)
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	version := storedApp(t, svc, app).Version
	edit := storedApp(t, svc, app)
	edit.HealthCheckPath = "/edited-after-the-switch"
	if err := svc.apps.Update(edit, edit.Version); err != nil {
		t.Fatal(err)
	}
	version = storedApp(t, svc, app).Version
	again, err := switchBackResult(svc, app, first)
	if err != nil || again.Moved || len(deploys.deploys) != 3 || deploys.switchWrites != 1 {
		t.Fatalf("repeat: %+v %v with %d entries, %d switch writes", again, err, len(deploys.deploys), deploys.switchWrites)
	}
	after := storedApp(t, svc, app)
	if after.Version != version || after.HealthCheckPath != "/edited-after-the-switch" {
		t.Errorf("a repeat touched the app: version %d (was %d), health check %q", after.Version, version, after.HealthCheckPath)
	}
}

func storedApp(t *testing.T, svc *AppDeployService, app *apphost.App) *apphost.App {
	t.Helper()
	stored, err := svc.apps.Get(app.ProjectID, app.ID)
	if err != nil || stored == nil {
		t.Fatalf("read the app: %v", err)
	}
	return stored
}

func TestSwitchBack_TheAppFollowsTheVersionWithItsDigestAndForgetsWhatTheWatcherSaw(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	withOldVersion(deploys, first)
	stored := storedApp(t, svc, app)
	stored.AutoDeploy, stored.ResolvedDigest = true, "sha256:"+strings.Repeat("ee", 32)
	stored.ImageWatch = &apphost.ImageWatch{Digest: "sha256:" + strings.Repeat("ff", 32), CheckedAt: time.Now()}
	if err := svc.apps.Update(stored, stored.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	followed := storedApp(t, svc, app)
	if followed.Image != oldImage || followed.ResolvedDigest != "sha256:1111" || followed.ImageWatch != nil {
		t.Errorf("app after the switch: image %q digest %q watch %v", followed.Image, followed.ResolvedDigest, followed.ImageWatch)
	}
}

func TestSwitchBack_TheImageWatcherDoesNotDeployOverASwitch(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	withOldVersion(deploys, first)
	stored := storedApp(t, svc, app)
	stored.AutoDeploy, stored.Status = true, apphost.StatusRunning
	if err := svc.apps.Update(stored, stored.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	resolver := &stubResolver{digest: movedDigest}
	svc.SetImageResolver(resolver)
	store := &watchStore{fakeAppStoreForDeploy: svc.apps.(*fakeAppStoreForDeploy), watches: map[string]apphost.ImageWatch{}}
	watcher := NewImageWatcher(store, svc, watchEvery)
	watcher.jitter = func(time.Duration) time.Duration { return 0 }
	watcher.now = func() time.Time { return time.Now().Add(2 * watchEvery) }
	watcher.CheckDue(context.Background())
	if len(deploys.deploys) != 3 {
		t.Errorf("the watcher deployed over the switch: %d entries", len(deploys.deploys))
	}
}

func TestSwitchBack_AtMostTenSwitchesInOneWindow(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	target := first
	for i := 0; i < maxSwitchesPerWindow; i++ {
		if _, err := switchBack(svc, app, target); err != nil {
			t.Fatalf("switch %d: %v", i+1, err)
		}
		target = map[string]string{first: second, second: first}[target]
	}
	before := len(deploys.deploys)
	kube.Calls = nil
	if _, err := switchBack(svc, app, target); !errors.Is(err, ErrSwitchBackTooOften) {
		t.Fatalf("switch %d: %v", maxSwitchesPerWindow+1, err)
	}
	if called(kube, "Slot:flip") || len(deploys.deploys) != before {
		t.Error("an eleventh switch moved traffic or wrote history")
	}
}

func TestSwitchBack_ARetryAfterTheWindowEndedStillRecordsWhatMoved(t *testing.T) {
	past := time.Now().Add(-time.Minute).UTC()
	t.Run("after a 502", func(t *testing.T) {
		svc, deploys, kube, app, first, _ := switchedApp(t, true)
		kube.SetSlotError("flip-route", errors.New("ingress refused"))
		first502, err := switchBackResult(svc, app, first)
		if !errors.Is(err, ErrSwitchBackRouteNotWritten) || first502.Deploy == nil {
			t.Fatalf("first call: %+v %v", first502, err)
		}
		kube.SetSlotError("flip-route", nil)
		deploys.edit(first502.Deploy.ID, func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = &past })
		again, err := switchBackResult(svc, app, first)
		if err != nil || again.Deploy.ID != first502.Deploy.ID || again.Moved {
			t.Fatalf("retry after the window: %+v %v", again, err)
		}
	})
	t.Run("after a crash before the record", func(t *testing.T) {
		svc, deploys, _, app, first, second := switchedApp(t, true)
		deploys.switchErr = errors.New("database down")
		if _, err := switchBack(svc, app, first); err == nil {
			t.Fatal("an unrecorded switch said it worked")
		}
		deploys.switchErr = nil
		deploys.edit(second, func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = &past })
		result, err := switchBackResult(svc, app, first)
		if err != nil || !result.Moved || result.Deploy == nil || len(deploys.deploys) != 3 {
			t.Fatalf("retry after the window: %+v %v, %d entries", result, err, len(deploys.deploys))
		}
	})
}

func TestSwitchBack_AMoveThatCouldNotBeRecordedIsReportedWithItsDeploys(t *testing.T) {
	svc, deploys, _, app, first, second := switchedApp(t, true)
	deploys.switchErr = errors.New("database down")
	result, err := switchBackResult(svc, app, first)
	if err == nil || !result.Moved || result.Deploy != nil || result.From != second || result.To != first {
		t.Fatalf("result %+v, err %v: the caller must be able to audit a move that was not recorded", result, err)
	}
}

func TestSwitchBack_RestoreRoutesAndTheResumeProxyCheckFollowTheSwitch(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	proxyImage := "ghcr.io/xtls/xray-core@sha256:" + strings.Repeat("22", 32)
	deploys.edit(first, func(d *apphost.Deploy) { d.Image, d.Config.Image = proxyImage, proxyImage })
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	if err := svc.restoreRoutes(context.Background(), testDeployNamespace, app); err != nil {
		t.Fatal(err)
	}
	if got := kube.RestoredRoutes[testDeployNamespace+"/"+app.ID]; got == nil || got.Image != proxyImage {
		t.Errorf("a resume restores the route of %+v, want the version that serves", got)
	}
	svc.SetProxyGuard(proxyGuardOn(&proxyAudit{}))
	if err := svc.refuseProxyOnResume(context.Background(), testDeployNamespace, app, "dev"); !errors.Is(err, abuse.ErrProxyApp) {
		t.Errorf("a resume must check the version that serves, got %v", err)
	}
}

func TestSwitchBack_CanGoForwardAgainInsideTheNewWindow(t *testing.T) {
	svc, _, kube, app, first, second := switchedApp(t, true)
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	if _, err := switchBack(svc, app, second); err != nil {
		t.Fatalf("forward again: %v", err)
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotGreen {
		t.Errorf("live slot %q, want green", live)
	}
}

func TestSwitchBack_RefusesWithNoStandbyAndChangesNothing(t *testing.T) {
	cases := map[string]func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error){
		"the flag is off": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, first, _ := switchedApp(t, false)
			_, err := switchBack(svc, app, first)
			return svc, kube, app, first, err
		},
		"a deploy that is not the one in the standby slot": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, _, second := switchedApp(t, true)
			_, err := switchBack(svc, app, second)
			return svc, kube, app, second, err
		},
		"a standby slot that holds no deploy": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, first, _ := blueGreenAppWithNoStandby(t)
			_, err := switchBack(svc, app, first)
			return svc, kube, app, first, err
		},
	}
	want := map[string]error{"the flag is off": ErrSwitchBackOff}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			_, kube, app, _, err := run(t)
			expected := want[name]
			if expected == nil {
				expected = ErrSwitchBackNoStandby
			}
			if !errors.Is(err, expected) {
				t.Fatalf("err %v, want %v", err, expected)
			}
			if called(kube, "Slot:flip") {
				t.Errorf("traffic was moved: %v", kube.Calls)
			}
			_ = app
		})
	}
}

func blueGreenAppWithNoStandby(t *testing.T) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, string, string) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.Calls = nil
	return svc, deploys, kube, app, deploys.deploys[0].ID, ""
}

func (f *fakeDeployStore) edit(id string, change func(*apphost.Deploy)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.ID == id {
			change(d)
		}
	}
}

func TestSwitchBack_AnExpiredWindowIsRefusedEvenWhileTheCopiesStillRun(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	past := time.Now().Add(-time.Minute).UTC()
	deploys.edit(second, func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = &past })
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackExpired) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved after the window ended")
	}
}

func TestSwitchBack_ARetiredOrMissingStandbyReportIsNoStandby(t *testing.T) {
	for name, change := range map[string]func(*apphost.Deploy){
		"retired phase": func(d *apphost.Deploy) { d.Spec.Report.Strategy.Phase = apphost.PhaseRetired },
		"no time":       func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = nil },
		"no strategy":   func(d *apphost.Deploy) { d.Spec.Report.Strategy = nil },
		"no report":     func(d *apphost.Deploy) { d.Spec.Report = nil },
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, first, second := switchedApp(t, true)
			deploys.edit(second, change)
			if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
				t.Fatalf("err %v", err)
			}
			if called(kube, "Slot:flip") {
				t.Error("traffic moved")
			}
		})
	}
}

func TestSwitchBack_ABusyAppIsRefusedBeforeAnythingIsRead(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	svc.claimer, svc.deployLeaseWait = busyClaimer{}, 0
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a busy app was touched: %v", kube.Calls)
	}
}

func TestSwitchBack_WaitsForNoUnfinishedDeploy(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackDeployRunning) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved under a running deploy")
	}
}

func TestSwitchBack_RefusesWhenTheTwoVersionsDifferInShape(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	deploys.edit(first, func(d *apphost.Deploy) { d.Config.Port = d.Config.Port + 1 })
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackShapeDiffers) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved to a version with another shape")
	}
}

func TestSwitchBack_ASuspendedOrgIsRefused(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	guardFor(t, svc, app.ProjectID, suspendedTestOrg)
	if _, err := switchBack(svc, app, first); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a suspended org's app was touched: %v", kube.Calls)
	}
}

func TestSwitchBack_AnUnknownTargetDeployIsNotFound(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	deploys.mu.Lock()
	deploys.deploys = deploys.deploys[:0:0]
	deploys.mu.Unlock()
	if _, err := switchBack(svc, app, first); err == nil {
		t.Fatal("a standby deploy with no record was switched to")
	}
}

func TestSwitchBack_AnAppWithADiskOrNoSlotRuntimeHasNoStandby(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	svc.runtime = runtimeWithoutSlots{svc.runtime}
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("no slot runtime: %v", err)
	}
	svc2, _, kube2, app2, first2, _ := switchedApp(t, true)
	changed := *app2
	changed.Disk = &apphost.AppDisk{Size: "1Gi", MountPath: "/data"}
	svc2.apps.(*fakeAppStoreForDeploy).apps[app2.ProjectID+"/"+app2.ID] = &changed
	if _, err := switchBack(svc2, app2, first2); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("disk: %v", err)
	}
	if called(kube, "Slot:flip") || called(kube2, "Slot:flip") {
		t.Error("traffic moved")
	}
}

func TestSwitchBack_CopiesThatAreGoneAreTheSameAsNoStandby(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	kube.SetSlotError("flip", fmt.Errorf("%w: standby has no ready copies to send traffic to", k8s.ErrAppRollout))
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if phase := deploys.getByID(second).Spec.Report.Strategy.Phase; phase != apphost.PhaseStandby {
		t.Errorf("a refused switch rewrote the report: %q", phase)
	}
}

func TestSwitchBack_AMoveThatLandedWithoutItsStopTimeStillSucceedsAndStampsTheOldSlot(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	kube.SetSlotError("flip-after-move", errors.New("deployment update refused"))
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatalf("err %v: the new version serves, so the switch back succeeded", err)
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen).IsZero() {
		t.Error("the old copies were left with no time to stop")
	}
}

func TestSwitchBack_TheTargetIdMustBeASafeNameBeforeAnythingElse(t *testing.T) {
	svc, _, kube, app, _, _ := switchedApp(t, true)
	if _, err := switchBack(svc, app, ""); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(strings.Join(kube.Calls, ","), "flip") {
		t.Error("traffic moved")
	}
}

func TestBlueGreenDeploy_TheServingDeploysReportNamesTheDeployKeptWarm(t *testing.T) {
	_, deploys, _, _, first, second := switchedApp(t, true)
	strategy := deploys.getByID(second).Spec.Report.Strategy
	if strategy.Phase != apphost.PhaseStandby || strategy.StandbyDeployID != first {
		t.Errorf("report %+v: it must name %s as the deploy a switch back goes to", strategy, first)
	}
}

func TestSwitchBack_AnEmptyIdIsNotTakenForAnEmptyStandbySlot(t *testing.T) {
	svc, _, kube, app, _, _ := blueGreenAppWithNoStandby(t)
	if _, err := switchBack(svc, app, ""); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved")
	}
}

func TestSwitchBack_ABiggerVersionWithTheBudgetUsedUpIsRefusedBeforeAnythingMoves(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	deploys.admitErr = &planbudget.Refusal{Dimension: "memory", Need: planbudget.Size{MemoryBytes: 1 << 30}}
	before := len(deploys.deploys)
	_, err := switchBack(svc, app, first)
	var refusal *planbudget.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("err %v, want the plan budget's refusal", err)
	}
	if called(kube, "Slot:flip") || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen || len(deploys.deploys) != before || deploys.switchWrites != 0 {
		t.Errorf("a refused switch moved or wrote something: %v", kube.Calls)
	}
}

func TestSwitchBack_AVersionThatNoLongerValidatesIsRefusedBeforeAnythingMoves(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	deploys.edit(first, func(d *apphost.Deploy) { d.Config.Image = "not an image" })
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackInvalid) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved to a version the app cannot hold")
	}
}

func TestSwitchBack_AnAdmissionIsAskedOnlyForAMoveThatIsStillToCome(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	kube.SetSlotError("flip-route", errors.New("ingress refused"))
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackRouteNotWritten) {
		t.Fatal(err)
	}
	asked := deploys.admitted
	deploys.admitErr = &planbudget.Refusal{Dimension: "memory"}
	kube.SetSlotError("flip-route", nil)
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatalf("a retry that only finishes what moved must not be refused by the budget: %v", err)
	}
	if deploys.admitted != asked {
		t.Error("the budget was asked again after traffic had moved")
	}
}

func TestSwitchBack_ARealDeployStartsANewWindowWithItsOwnCount(t *testing.T) {
	svc, deploys, _, app, first, second := switchedApp(t, true)
	target := first
	for i := 0; i < maxSwitchesPerWindow; i++ {
		if _, err := switchBack(svc, app, target); err != nil {
			t.Fatalf("switch %d: %v", i+1, err)
		}
		target = map[string]string{first: second, second: first}[target]
	}
	if _, err := switchBack(svc, app, target); !errors.Is(err, ErrSwitchBackTooOften) {
		t.Fatalf("at the cap: %v", err)
	}
	third := secondDeploy(t, svc, app)
	warm := deploys.getByID(third.ID).Spec.Report.Strategy.StandbyDeployID
	if _, err := switchBack(svc, app, warm); err != nil {
		t.Fatalf("a new deploy is a new window: %v", err)
	}
}

func TestSwitchBack_ARetryAtTheCapStillFinishesTheSwitchThatReachedIt(t *testing.T) {
	svc, _, kube, app, first, second := switchedApp(t, true)
	target := first
	for i := 0; i < maxSwitchesPerWindow-1; i++ {
		if _, err := switchBack(svc, app, target); err != nil {
			t.Fatal(err)
		}
		target = map[string]string{first: second, second: first}[target]
	}
	kube.SetSlotError("flip-route", errors.New("ingress refused"))
	if _, err := switchBack(svc, app, target); !errors.Is(err, ErrSwitchBackRouteNotWritten) {
		t.Fatalf("the last switch the window allows: %v", err)
	}
	kube.SetSlotError("flip-route", nil)
	if _, err := switchBack(svc, app, target); err != nil {
		t.Fatalf("the retry of a switch already counted must not be refused as one too many: %v", err)
	}
}

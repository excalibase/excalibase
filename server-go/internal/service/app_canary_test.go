package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// canaryService is a deploy service whose app (three copies) asks for a canary and has been deployed once.
func canaryService(t *testing.T, mutate func(*apphost.App)) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App) {
	t.Helper()
	app := sampleDeployApp()
	app.Replicas, app.Tier = 3, domain.Standard
	app.DeployStrategy = apphost.StrategyCanary
	if mutate != nil {
		mutate(app)
	}
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppCanary))
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = int32(app.Replicas)
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	kube.Calls = nil
	return svc, deploys, kube, app
}

// runningCanary deploys the second version as a canary and checks it took traffic.
func runningCanary(t *testing.T, svc *AppDeployService, deploys *fakeDeployStore, kube *k8s.MockClient, app *apphost.App) *apphost.Deploy {
	t.Helper()
	returned := secondDeploy(t, svc, app)
	deploy := deploys.getByID(returned.ID)
	if deploy.Status != apphost.DeployStatusCanary {
		t.Fatalf("status %q (%s), want canary", deploy.Status, deploy.FailureReason)
	}
	if canary := kube.CanaryOf(testDeployNamespace, app.Name); canary == nil || canary.Phase != k8s.CanaryLive {
		t.Fatalf("canary %+v, want a live one", canary)
	}
	return deploy
}

func appVersionOf(t *testing.T, svc *AppDeployService, app *apphost.App) int {
	t.Helper()
	current, err := svc.lookupApp(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	return current.Version
}

func TestCanary_ACanaryRunsItsCopiesBesideTheLiveSlotAndTakesItsShare(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	before := time.Now()
	deploy := runningCanary(t, svc, deploys, kube, app)

	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotBlue {
		t.Errorf("live slot %q: a canary never moves the live slot", got)
	}
	canary := kube.CanaryOf(testDeployNamespace, app.Name)
	if canary.Slot != k8s.SlotGreen || canary.Copies != 1 {
		t.Errorf("canary %+v, want one copy in green", canary)
	}
	if canary.Until.Before(before.Add(29*time.Minute)) || canary.Until.After(time.Now().Add(31*time.Minute)) {
		t.Errorf("hold until %v, want the 30 minute default", canary.Until)
	}
	report := deploy.Spec.Report
	if report == nil || report.Strategy == nil || report.Strategy.Kind != apphost.StrategyCanary || report.Strategy.Phase != apphost.PhaseCanary ||
		report.Strategy.CanaryPercent != 25 || report.Strategy.CanaryCopies != 1 || report.Strategy.CanaryUntil == nil {
		t.Fatalf("report %+v", report.Strategy)
	}
	if deploy.FinishedAt != nil {
		t.Error("a running canary is not finished")
	}
}

func TestCanary_TheShareFollowsTheSetting(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, func(a *apphost.App) { a.CanaryPercent = 50 })
	runningCanary(t, svc, deploys, kube, app)
	if got := kube.CanaryOf(testDeployNamespace, app.Name).Copies; got != 3 {
		t.Errorf("a half share of three copies runs %d, want 3", got)
	}
}

func TestCanary_RunsAsRollingAndSaysWhy(t *testing.T) {
	cases := []struct {
		name   string
		flags  []features.Feature
		mutate func(*apphost.App)
		want   string
	}{
		{"flag off", []features.Feature{features.AppBlueGreen}, nil, apphost.UnavailableFlagOff},
		{"credit burn without canary billing", []features.Feature{features.AppBlueGreen, features.AppCanary, features.CreditBurn}, nil, apphost.UnavailableCanaryUnbilled},
		{"share unreachable", []features.Feature{features.AppBlueGreen, features.AppCanary}, func(a *apphost.App) { a.Replicas, a.CanaryPercent = 1, 10 }, apphost.UnavailableCanaryPercent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, deploys, kube, app := canaryService(t, tc.mutate)
			svc.SetFeatureFlags(features.NewStatic(tc.flags...))
			deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
			if deploy.Status != apphost.DeployStatusSucceeded || kube.CanaryOf(testDeployNamespace, app.Name) != nil {
				t.Fatalf("status %q (%s), canary %+v: want a rolling deploy", deploy.Status, deploy.FailureReason, kube.CanaryOf(testDeployNamespace, app.Name))
			}
			if report := deploy.Spec.Report; report == nil || report.Strategy == nil || report.Strategy.Unavailable != tc.want {
				t.Errorf("report %+v, want %q", report, tc.want)
			}
		})
	}
}

func TestCanary_CopiesThatNeverGetReadyChangeNothing(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	kube.AppRolloutErr[testDeployNamespace+"/"+greenName(app)] = fmt.Errorf("%w: CrashLoopBackOff", k8s.ErrAppRollout)
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", deploy.Status)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the canary record outlived a canary that never started")
	}
	if _, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); ok {
		t.Error("the copies of a canary that never started are still there")
	}
}

func TestCanary_PromoteIsTheBlueGreenSwitch(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	first := deployAtRevision(deploys, app.ID, 1)
	deploy := runningCanary(t, svc, deploys, kube, app)

	promoted, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app))
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if promoted.Status != apphost.DeployStatusSucceeded || promoted.FinishedAt == nil {
		t.Fatalf("status %q after promote", promoted.Status)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotGreen {
		t.Errorf("live slot %q, want green", got)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the canary outlived its promote")
	}
	if !called(kube, "Slot:canary-scale") {
		t.Error("the canary was not scaled to the app's copies before the switch")
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the old copies got no standby: a switch back must be possible as after blue-green")
	}
	strategy := promoted.Spec.Report.Strategy
	if strategy.Phase != apphost.PhaseStandby || strategy.StandbyDeployID != first.ID {
		t.Errorf("report %+v, want standby on %s", strategy, first.ID)
	}
}

func TestCanary_PromoteIsRefusedUnlessThatDeployIsTheLiveCanary(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	ctx := context.Background()
	version := appVersionOf(t, svc, app)
	if _, err := svc.PromoteCanary(ctx, app.ProjectID, app.ID, "not-the-canary", version); !errors.Is(err, apphost.ErrDeployNotFound) {
		t.Errorf("unknown deploy: %v", err)
	}
	if _, err := svc.PromoteCanary(ctx, app.ProjectID, app.ID, deploy.ID, version+1); !errors.Is(err, apphost.ErrAppVersionConflict) {
		t.Errorf("stale version: %v", err)
	}
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))
	if _, err := svc.PromoteCanary(ctx, app.ProjectID, app.ID, deploy.ID, version); !errors.Is(err, ErrCanaryOff) {
		t.Errorf("flag off: %v", err)
	}
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen, features.AppCanary))
	if _, err := svc.AbortCanary(ctx, app.ProjectID, app.ID, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PromoteCanary(ctx, app.ProjectID, app.ID, deploy.ID, version); !errors.Is(err, ErrCanaryNotRunning) {
		t.Errorf("a promote after an abort: %v, want ErrCanaryNotRunning", err)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotBlue {
		t.Errorf("a refused promote moved traffic to %q", got)
	}
}

func TestCanary_APromoteWhoseCopiesDoNotGetReadyKeepsTheCanary(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.AppRolloutErr[testDeployNamespace+"/"+greenName(app)] = fmt.Errorf("%w: no room", k8s.ErrAppRollout)
	answered, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app))
	if err != nil {
		t.Fatal(err)
	}
	if strategy := answered.Spec.Report.Strategy; strategy.Phase != apphost.PhaseCanary || strategy.PromoteError == "" || strategy.PromoteAt != nil {
		t.Errorf("report %+v, want a running canary that says why its promote ended", strategy)
	}
	canary := kube.CanaryOf(testDeployNamespace, app.Name)
	if canary == nil || canary.Copies != 1 || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Errorf("canary %+v: want it kept at its one copy, traffic still split", canary)
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q, want the canary still running", got)
	}
}

func TestCanary_AbortSendsEverythingBackAndRemovesTheCopies(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	svc.SetFeatureFlags(features.NewStatic()) // an abort is never behind the flag
	aborted, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID)
	if err != nil {
		t.Fatalf("abort: %v", err)
	}
	if aborted.Status != apphost.DeployStatusAborted || aborted.Spec.Report.Strategy.AbortReason != apphost.CanaryAbortAsked {
		t.Fatalf("status %q report %+v", aborted.Status, aborted.Spec.Report.Strategy)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("the canary still takes traffic after an abort")
	}
	if _, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); ok {
		t.Error("the canary's copies are still there")
	}
	again, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID)
	if err != nil || again.Status != apphost.DeployStatusAborted {
		t.Errorf("a second abort = %v, %v; want the same aborted deploy", again, err)
	}
}

func TestCanary_AbortClosesTheRouteBeforeRemovingTheCopies(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.Calls = nil
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); err != nil {
		t.Fatal(err)
	}
	closed, discarded := -1, -1
	for i, call := range kube.Calls {
		switch call {
		case "Slot:canary-close":
			closed = i
		case "Slot:discard":
			discarded = i
		}
	}
	if closed < 0 || discarded < 0 || closed > discarded {
		t.Errorf("calls %v: the route must stop sending to the canary before its copies go", kube.Calls)
	}
}

func TestCanary_AnAbortThatCannotCloseTheRouteChangesNothing(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	kube.SetSlotError("canary-close", errors.New("api down"))
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); err == nil {
		t.Fatal("an abort that could not close the route succeeded")
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q: a failed abort must leave the canary to be aborted again", got)
	}
	if _, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !ok {
		t.Error("the copies went while the route still sent them traffic")
	}
}

func TestCanary_ANewDeployEndsTheCanaryFirst(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	canary := runningCanary(t, svc, deploys, kube, app)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))
	next := deploys.getByID(secondDeploy(t, svc, app).ID)
	if got := deploys.getByID(canary.ID); got.Status != apphost.DeployStatusAborted || got.Spec.Report.Strategy.AbortReason != apphost.CanaryAbortNewDeploy {
		t.Errorf("the replaced canary is %q (%+v), want aborted by the new deploy", got.Status, got.Spec.Report)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the canary still takes traffic")
	}
	if next.Status != apphost.DeployStatusSucceeded {
		t.Errorf("the new deploy is %q: %s", next.Status, next.FailureReason)
	}
}

func TestCanary_NoSwitchBackWhileACanaryRuns(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	runningCanary(t, svc, deploys, kube, app)
	first := deployAtRevision(deploys, app.ID, 1)
	_, err := svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, first.ID, appVersionOf(t, svc, app), apphost.DeployOrigin{}, false)
	if !errors.Is(err, ErrSwitchBackDeployRunning) {
		t.Fatalf("a switch back beside a canary: %v, want ErrSwitchBackDeployRunning", err)
	}
}

func TestCanary_TheSweepAbortsAtTheEndOfTheHold(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	if ended := svc.SweepCanaries(context.Background(), time.Now()); ended != 0 {
		t.Fatalf("the sweep ended %d canaries inside their hold", ended)
	}
	if ended := svc.SweepCanaries(context.Background(), time.Now().Add(31*time.Minute)); ended != 1 {
		t.Fatalf("the sweep ended %d canaries past their hold, want 1", ended)
	}
	got := deploys.getByID(deploy.ID)
	if got.Status != apphost.DeployStatusAborted || got.Spec.Report.Strategy.AbortReason != apphost.CanaryAbortHoldEnded {
		t.Errorf("status %q report %+v", got.Status, got.Spec.Report.Strategy)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the canary still takes traffic after its hold")
	}
}

func TestCanary_TheSweepAbortsAnUnhealthyCanaryEvenWithTheFlagOff(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	svc.SetFeatureFlags(features.NewStatic())
	kube.SetCanaryProblem(testDeployNamespace, app.Name, "CrashLoopBackOff: exit 1")
	if ended := svc.SweepCanaries(context.Background(), time.Now()); ended != 1 {
		t.Fatalf("ended %d, want the unhealthy canary", ended)
	}
	if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusAborted || got.Spec.Report.Strategy.AbortReason != apphost.CanaryAbortUnhealthy {
		t.Errorf("status %q report %+v", got.Status, got.Spec.Report.Strategy)
	}
}

func TestCanary_TheSweepRemovesAStartingCanaryWhoseDeployEnded(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	ctx := context.Background()
	if err := kube.BeginCanary(ctx, testDeployNamespace, app.Name, app.ID, k8s.SlotGreen); err != nil {
		t.Fatal(err)
	}
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, "lost-deploy")
	if ended := svc.SweepCanaries(ctx, time.Now()); ended != 0 {
		t.Fatalf("a starting canary inside its grace was ended (%d)", ended)
	}
	kube.SetCanarySince(testDeployNamespace, app.Name, time.Now().Add(-time.Hour))
	if ended := svc.SweepCanaries(ctx, time.Now()); ended != 1 {
		t.Fatalf("ended %d, want the canary a lost deploy left", ended)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the starting canary is still recorded")
	}
	if _, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); ok {
		t.Error("its copies are still there")
	}
	_ = deploys
}

func deployAtRevision(deploys *fakeDeployStore, appID string, revision int) *apphost.Deploy {
	deploys.mu.Lock()
	defer deploys.mu.Unlock()
	for _, d := range deploys.deploys {
		if d.AppID == appID && d.Revision == revision {
			copied := *d
			return &copied
		}
	}
	return nil
}

func TestCanary_APauseEndsTheCanaryFirst(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, func(a *apphost.App) { a.Status = apphost.StatusRunning })
	deploy := runningCanary(t, svc, deploys, kube, app)
	if _, err := svc.PauseApp(context.Background(), app.ProjectID, app.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusAborted || got.Spec.Report.Strategy.AbortReason != apphost.CanaryAbortStopped {
		t.Errorf("status %q report %+v, want aborted by the stop", got.Status, got.Spec.Report)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("the canary outlived the pause, so a resume would bring it back")
	}
}

func TestCanary_AbortRefusesADeployThatIsNoCanary(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	runningCanary(t, svc, deploys, kube, app)
	first := deployAtRevision(deploys, app.ID, 1)
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, first.ID); !errors.Is(err, ErrCanaryNotRunning) {
		t.Fatalf("abort of the serving deploy: %v, want ErrCanaryNotRunning", err)
	}
	if got := deployAtRevision(deploys, app.ID, 1); got.Status != apphost.DeployStatusSucceeded || got.Spec.Report != nil && got.Spec.Report.Strategy != nil && got.Spec.Report.Strategy.Phase == apphost.PhaseAborted {
		t.Errorf("the serving deploy was rewritten: %q %+v", got.Status, got.Spec.Report)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) == nil {
		t.Error("an abort of another deploy ended the canary")
	}
}

func TestCanary_AnAbortedImageDeployLeavesTheAppOnTheImageThatServes(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	before, err := svc.lookupApp(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetImageResolver(&stubResolver{digest: resolvedDigest})
	returned, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, "ghcr.io/acme/storefront:next", ciOrigin())
	if err != nil {
		t.Fatal(err)
	}
	if got := deploys.getByID(returned.ID).Status; got != apphost.DeployStatusCanary {
		t.Fatalf("status %q", got)
	}
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, returned.ID); err != nil {
		t.Fatal(err)
	}
	after, err := svc.lookupApp(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Image != before.Image || after.ResolvedDigest != before.ResolvedDigest {
		t.Errorf("after the abort the app is on %q %q, want %q %q: a plain deploy would bring the canary back",
			after.Image, after.ResolvedDigest, before.Image, before.ResolvedDigest)
	}
	_ = kube
}

func TestCanary_TheSweeperEndsCanariesOnEveryTickEvenWithTheFlagsOff(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	svc.SetFeatureFlags(features.NewStatic())
	kube.SetCanaryProblem(testDeployNamespace, app.Name, "CrashLoopBackOff: exit 1")
	svc.sweepStandbys(context.Background())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusAborted {
		t.Errorf("status %q: the first sweep tick with blue-green off must still end the canary", got)
	}
}

func TestCanary_TheCanaryStatusIsWrittenWhileTheLeaseIsHeld(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	leaseFree := false
	deploys.onStatus = func(_, status string) {
		if status != apphost.DeployStatusCanary {
			return
		}
		if release, err := svc.holdApp(context.Background(), app.ProjectID, app.ID, OperationDeploy); err == nil {
			leaseFree = true
			release()
		}
	}
	runningCanary(t, svc, deploys, kube, app)
	if leaseFree {
		t.Error("the canary status was written after the lease was let go: a sweep in the gap would end a healthy canary")
	}
}

func TestCanary_ACanaryWhoseStatusCannotBeWrittenTakesNoTraffic(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploys.statusErr = map[string]error{apphost.DeployStatusCanary: errors.New("db down")}
	returned := secondDeploy(t, svc, app)
	if kube.CanaryOf(testDeployNamespace, app.Name) != nil {
		t.Error("a canary the store never recorded still takes traffic")
	}
	if _, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); ok {
		t.Error("its copies are still there")
	}
	if got := deploys.getByID(returned.ID).Status; got != apphost.DeployStatusFailed {
		t.Errorf("status %q, want failed", got)
	}
}

func TestCanary_TheSweepLeavesACanaryAloneWhenItsDeployCannotBeRead(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	deploys.mu.Lock()
	deploys.getErr = errors.New("db down")
	deploys.mu.Unlock()
	if ended := svc.SweepCanaries(context.Background(), time.Now()); ended != 0 {
		t.Fatalf("ended %d canaries on a read error", ended)
	}
	if kube.CanaryOf(testDeployNamespace, app.Name) == nil {
		t.Error("a healthy canary was ended because its deploy could not be read")
	}
	deploys.mu.Lock()
	deploys.getErr = nil
	deploys.mu.Unlock()
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusCanary {
		t.Errorf("status %q", got)
	}
}

func TestCanary_TheSweepEndsACanaryRecordTheClusterLostPastItsHold(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	// The cluster lost the canary (a recreated Service): only the record says one runs.
	if err := kube.CloseCanary(context.Background(), testDeployNamespace, app.Name, app.ID); err != nil {
		t.Fatal(err)
	}
	if ended := svc.SweepCanaries(context.Background(), time.Now()); ended != 0 {
		t.Fatalf("ended %d inside the hold", ended)
	}
	if ended := svc.SweepCanaries(context.Background(), time.Now().Add(31*time.Minute)); ended != 1 {
		t.Fatalf("ended %d past the hold, want the lost canary", ended)
	}
	if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusAborted {
		t.Errorf("status %q, want aborted so switch back works again", got.Status)
	}
}

func TestCanary_APromoteWhoseRecordFailedIsNeverAbortedAndTheSweepRecordsIt(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	deploys.mu.Lock()
	deploys.finishCanaryErr = errors.New("db down")
	deploys.mu.Unlock()
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	if got := deploys.getByID(deploy.ID); !promoting(got) {
		t.Fatalf("status %q report %+v, want it still promoting", got.Status, got.Spec.Report.Strategy)
	}
	deploys.mu.Lock()
	deploys.finishCanaryErr = nil
	deploys.mu.Unlock()
	if _, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, deploy.ID); !errors.Is(err, ErrCanaryNotRunning) {
		t.Fatalf("abort of the version that serves: %v, want ErrCanaryNotRunning", err)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotGreen {
		t.Fatalf("live slot %q", got)
	}
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSucceeded {
		t.Errorf("status %q: the version that serves is recorded as promoted", got)
	}
}

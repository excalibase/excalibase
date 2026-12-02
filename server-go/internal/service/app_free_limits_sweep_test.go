package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// switchPlan is an organisation whose plan the test changes.
type switchPlan struct {
	mu   sync.Mutex
	tier domain.TierType
}

func (p *switchPlan) set(tier domain.TierType) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tier = tier
}

func (p *switchPlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tier, nil
}

// runningOn deploys the app under a plan with the flag as given, and marks it running.
func runningOn(t *testing.T, tier domain.TierType, flagOn bool) (*AppDeployService, *switchPlan, *k8s.MockClient, *apphost.App) {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	plan := &switchPlan{tier: tier}
	svc.SetPlanTiers(plan)
	svc.SetFreeLimits(limitsFor(plan, flagOn))
	svc.limitPause = 0
	deploy, err := svc.DeployAppAs(context.Background(), app.ProjectID, app.ID, apphost.DeployOrigin{Actor: "dev"})
	if err != nil || deploys.getByID(deploy.ID).Status != apphost.DeployStatusSucceeded {
		t.Fatalf("deploy: %v %+v", err, deploys.getByID(deploy.ID))
	}
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusRunning
	setStoredApp(svc, stored)
	return svc, plan, kube, app
}

func appliedLimits(kube *k8s.MockClient, app *apphost.App) (int64, bool) {
	limits := kube.AppLimitsOf(testDeployNamespace, app.Name)
	return limits.EgressBitsPerSecond, limits.DenyWebSocket
}

func deployCount(svc *AppDeployService, app *apphost.App) int {
	all, _ := svc.deploys.ListByApp(app.ProjectID, app.ID, 50)
	return len(all)
}

func TestAPlanUpgradeLiftsTheCapOfARunningApp(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Fatalf("a Free app starts capped: %d %v", bps, deny)
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 0 || deny {
		t.Errorf("an upgrade must lift the cap at once: %d %v", bps, deny)
	}
}

func TestAPlanDowngradeCapsARunningApp(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Standard, true)
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Fatalf("a Standard app starts uncapped: %d", bps)
	}
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("a downgrade must cap at once: %d %v", bps, deny)
	}
}

func TestTurningTheFlagOnCapsAppsAlreadyRunning(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, false)
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Fatalf("with the flag off nothing is capped: %d", bps)
	}
	svc.SetFreeLimits(limitsFor(plan, true))
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("an app running when the flag is turned on must be capped: %d %v", bps, deny)
	}
}

func TestTurningTheFlagOffLiftsTheCapOfAppsRunning(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.SetFreeLimits(limitsFor(plan, false))
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Errorf("flag off, no cap: %d", bps)
	}
}

func kubeCallsWith(kube *k8s.MockClient, prefix string) int {
	n := 0
	for _, call := range kube.Calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// A limit change is not a deploy: no deploy row, no workload apply, no image resolved.
func TestAPlanChangeMakesNoDeployAndAppliesNoWorkload(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	deploysBefore, appliesBefore := deployCount(svc, app), kubeCallsWith(kube, "ApplyAppWorkload:")
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 1 {
		t.Fatalf("the app's limits were applied %d times, want 1", got)
	}
	if got := deployCount(svc, app); got != deploysBefore {
		t.Errorf("a deploy row was made: %d, was %d", got, deploysBefore)
	}
	if got := kubeCallsWith(kube, "ApplyAppWorkload:"); got != appliesBefore {
		t.Errorf("the whole workload was applied again: %d, was %d", got, appliesBefore)
	}
}

func TestAnAppAlreadyAtItsPlansLimitsIsLeftAlone(t *testing.T) {
	svc, _, kube, _ := runningOn(t, domain.Free, true)
	svc.EnforceFreeLimits(context.Background())
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("nothing to change, yet limits were applied %d times", got)
	}
}

func TestAStoppedAppIsLeftForItsResume(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusStopped
	setStoredApp(svc, stored)
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Errorf("a stopped app is not changed by a sweep: %d", bps)
	}
}

// An app with a deploy in flight (pending, or rolling, which includes a restore being waited on) is
// never touched: that deploy carries the plan's limits itself.
func TestASweepNeverSupersedesADeployInFlight(t *testing.T) {
	for _, status := range []string{apphost.DeployStatusPending, apphost.DeployStatusRolling} {
		t.Run(status, func(t *testing.T) {
			svc, plan, kube, app := runningOn(t, domain.Free, true)
			seedUnfinishedDeploy(t, svc.deploys.(*fakeDeployStore), app, status)
			plan.set(domain.Standard)
			svc.EnforceFreeLimits(context.Background())
			if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
				t.Errorf("a newest %s deploy: limits applied %d times", status, got)
			}
		})
	}
}

func TestASweepLeavesAnAppWithALocalRolloutAlone(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.active[app.ID] = &activeRollout{deployID: "d", revision: 99, cancel: func() {
		// the rollout is the test's stand-in; nothing to cancel
	}}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("an app rolling out was changed %d times", got)
	}
}

// secondApp is a second running app of the same project, deployed under the same plan.
func secondApp(t *testing.T, svc *AppDeployService, first *apphost.App) *apphost.App {
	t.Helper()
	app := sampleDeployApp()
	app.ID, app.Name = "app-two", "second"
	setStoredApp(svc, app)
	deploy, err := svc.DeployAppAs(context.Background(), app.ProjectID, app.ID, apphost.DeployOrigin{Actor: "dev"})
	if err != nil || svc.deploys.(*fakeDeployStore).getByID(deploy.ID).Status != apphost.DeployStatusSucceeded {
		t.Fatalf("deploy second app: %v", err)
	}
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusRunning
	setStoredApp(svc, stored)
	return app
}

// One app at a time: the next waits for the previous one's rollout, then a pause.
func TestTheSweepChangesOneAppAtATimeWithAPauseBetween(t *testing.T) {
	svc, plan, kube, first := runningOn(t, domain.Free, true)
	secondApp(t, svc, first)
	svc.limitPause = 60 * time.Millisecond
	var events []string
	var ended time.Time
	var gap time.Duration
	kube.AppRolloutFunc = func(_ context.Context, _, name, deployID string, _ time.Duration) error {
		if deployID != "" {
			return nil
		}
		events = append(events, "start "+name)
		if !ended.IsZero() {
			gap = time.Since(ended)
		}
		time.Sleep(20 * time.Millisecond)
		events = append(events, "end "+name)
		ended = time.Now()
		return nil
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if len(events) != 4 || !strings.HasPrefix(events[1], "end") || !strings.HasPrefix(events[2], "start") {
		t.Fatalf("rollouts overlapped or were missed: %v", events)
	}
	if gap < svc.limitPause {
		t.Errorf("the next app started %s after the previous rollout, want at least %s", gap, svc.limitPause)
	}
}

// A plan change made while a pass runs is not lost: the pass runs again when it ends.
func TestAChangeDuringASweepMakesItRunAgain(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	flipped := false
	kube.AppRolloutFunc = func(ctx context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID == "" && !flipped {
			flipped = true
			plan.set(domain.Free) // the owner downgraded again meanwhile
			svc.RequestFreeLimitsSweep(ctx)
		}
		return nil
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("the change made mid-sweep was lost: %d %v", bps, deny)
	}
}

// A second sweep asked for while one runs does not run beside it; the running one repeats.
func TestASweepAskedForWhileOneRunsDoesNotRunBesideIt(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	var inside, overlap atomic.Int32
	kube.AppRolloutFunc = func(ctx context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID != "" {
			return nil
		}
		if inside.Add(1) == 1 {
			plan.set(domain.Free)
			svc.EnforceFreeLimits(ctx) // asked for from inside: must return at once
			overlap.Add(inside.Load() - 1)
		}
		inside.Add(-1)
		return nil
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if overlap.Load() != 0 {
		t.Errorf("two sweeps ran at once")
	}
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Errorf("the repeated pass did not run: %d", bps)
	}
}

type togglingLeader struct{ leading atomic.Bool }

func (l *togglingLeader) IsLeader(context.Context) (bool, error) { return l.leading.Load(), nil }

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The first pass after boot waits for the rollout sweeper: deploys left unfinished are settled
// first, so the sweep never races a deploy the sweeper is about to finish.
func TestTheBootSweepWaitsForTheRolloutSweeper(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	seedUnfinishedDeploy(t, svc.deploys.(*fakeDeployStore), app, apphost.DeployStatusRolling)
	plan.set(domain.Standard)
	leader := &togglingLeader{}
	leader.leading.Store(true)
	var limitRollouts atomic.Int32
	kube.AppRolloutFunc = func(_ context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID == "" {
			limitRollouts.Add(1)
		}
		return nil
	}
	stop := svc.StartFreeLimitSweeper(context.Background(), leader, 5*time.Millisecond)
	defer stop()
	time.Sleep(80 * time.Millisecond)
	if limitRollouts.Load() != 0 {
		t.Fatal("the limits were swept before the rollout sweeper ran")
	}
	svc.sweepIfLeader(context.Background(), leader) // the rollout sweeper's first pass settles the unfinished deploy
	waitUntil(t, "the limits to follow", func() bool { return limitRollouts.Load() == 1 })
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Errorf("the app is not at its plan's limits: %d", bps)
	}
}

func TestOnlyTheLeadingReplicaSweepsLimits(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Free, true)
	svc.rolloutsResumed.Store(true)
	plan.set(domain.Standard)
	leader := &togglingLeader{}
	var limitRollouts atomic.Int32
	kube.AppRolloutFunc = func(_ context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID == "" {
			limitRollouts.Add(1)
		}
		return nil
	}
	stop := svc.StartFreeLimitSweeper(context.Background(), leader, 5*time.Millisecond)
	defer stop()
	time.Sleep(80 * time.Millisecond)
	if limitRollouts.Load() != 0 {
		t.Fatal("a replica that is not leading changed an app")
	}
	leader.leading.Store(true)
	waitUntil(t, "the leader to sweep", func() bool { return limitRollouts.Load() == 1 })
}

func TestAPlanChangeIsSweptByTheLeaderAtItsNextTick(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.rolloutsResumed.Store(true)
	leader := &togglingLeader{}
	leader.leading.Store(true)
	stop := svc.StartFreeLimitSweeper(context.Background(), leader, 5*time.Millisecond)
	defer stop()
	time.Sleep(50 * time.Millisecond) // the first pass finds nothing to change
	plan.set(domain.Standard)
	svc.RequestFreeLimitsSweep(context.Background())
	waitUntil(t, "the upgrade to reach the app", func() bool {
		bps, _ := appliedLimits(kube, app)
		return bps == 0
	})
}

// claimThen runs a step just before the lease is granted, as another replica's deploy would.
type claimThen struct {
	inner ProjectOperationClaimer
	step  func()
}

func (c claimThen) Claim(ctx context.Context, key string, op ProjectOperation) (func(), bool, error) {
	if c.step != nil {
		c.step()
	}
	return c.inner.Claim(ctx, key, op)
}

// A deploy that starts between the check and the lease is not superseded, and nothing panics on it.
func TestADeployStartedBeforeTheLeaseIsTakenIsLeftAlone(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.claimer = claimThen{inner: svc.claimer, step: func() {
		seedUnfinishedDeploy(t, svc.deploys.(*fakeDeployStore), app, apphost.DeployStatusPending)
	}}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("the limits were applied over a deploy that had started: %d", got)
	}
}

func TestAnAppHeldByAnotherOperationIsSkippedUntilTheNextPass(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	release, err := svc.holdApp(context.Background(), app.ProjectID, app.ID, OperationDeploy)
	if err != nil {
		t.Fatal(err)
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Fatalf("applied while another operation held the app: %d", got)
	}
	release()
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Errorf("the next pass must apply it: %d", bps)
	}
}

func TestAFailedChangeIsLeftForTheNextPass(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	kube.ApplyAppLimitsErr = errors.New("api down")
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Fatalf("a failed change must not look applied: %d", bps)
	}
	kube.ApplyAppLimitsErr = nil
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Errorf("the retry must apply: %d", bps)
	}
}

// A rollout that did not settle still counts as a change made, so the next app is given time.
func TestARolloutThatDoesNotSettleStillPausesTheSweep(t *testing.T) {
	svc, plan, kube, first := runningOn(t, domain.Free, true)
	secondApp(t, svc, first)
	svc.limitPause = 50 * time.Millisecond
	var starts []time.Time
	kube.AppRolloutFunc = func(_ context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID != "" {
			return nil
		}
		starts = append(starts, time.Now())
		return fmt.Errorf("%w: pods not ready", k8s.ErrAppRollout)
	}
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if len(starts) != 2 || starts[1].Sub(starts[0]) < svc.limitPause {
		t.Errorf("the next app must wait the pause after a rollout that failed: %v", starts)
	}
}

func TestACustomDomainFollowsAChangedApp(t *testing.T) {
	svc, plan, _, app := runningOn(t, domain.Free, true)
	var synced []string
	svc.SetDomainSync(func(_ context.Context, _ string, served *apphost.App) error {
		synced = append(synced, served.ID)
		return errors.New("one domain failed") // logged, never fails the change
	})
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if len(synced) != 1 || synced[0] != app.ID {
		t.Errorf("domains synced for %v", synced)
	}
}

func TestAnInternalAppIsNotChangedForAWebSocketRuleItDoesNotHave(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Internal = true
	setStoredApp(svc, stored)
	kube.AppWorkloads[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)].Limits.DenyWebSocket = false
	plan.set(domain.Free) // same plan: only the WebSocket rule differs, and an internal app has none
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times for a rule the app cannot have", got)
	}
}

type failingPlan struct{}

func (failingPlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return "", errors.New("plan store down")
}

func TestAPlanThatCannotBeReadChangesNothing(t *testing.T) {
	svc, _, kube, _ := runningOn(t, domain.Free, true)
	svc.SetPlanTiers(failingPlan{})
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times with no plan to go by", got)
	}
}

func TestASweepWithNoLimitsConfiguredDoesNothing(t *testing.T) {
	svc, _, kube, _ := runningOn(t, domain.Free, true)
	svc.SetFreeLimits(nil)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times", got)
	}
}

type brokenLeader struct{}

func (brokenLeader) IsLeader(context.Context) (bool, error) {
	return false, errors.New("lock store down")
}

func TestALeadershipCheckThatFailsSweepsNothing(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Free, true)
	svc.rolloutsResumed.Store(true)
	plan.set(domain.Standard)
	svc.limitSweepIfLeader(context.Background(), brokenLeader{})
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times without leadership", got)
	}
}

type unlistableInstances struct{ storage.InstanceStore }

func (unlistableInstances) FindAll() ([]*domain.DatabaseInstance, error) {
	return nil, errors.New("platform db down")
}

type failingAppList struct{ apphost.Store }

func (failingAppList) List(string) ([]*apphost.App, error) {
	return nil, errors.New("platform db down")
}

func TestASweepThatCannotListProjectsOrAppsChangesNothing(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Free, true)
	plan.set(domain.Standard)
	realInstances, realApps := svc.instances, svc.apps
	svc.instances = unlistableInstances{realInstances}
	svc.EnforceFreeLimits(context.Background())
	svc.instances, svc.apps = realInstances, failingAppList{realApps}
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times with nothing listed", got)
	}
}

func TestASweepStopsWhenItsContextEnds(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Free, true)
	plan.set(domain.Standard)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.EnforceFreeLimits(ctx)
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times after the sweep was stopped", got)
	}
}

// A deploy that failed leaves the last succeeded one serving; an org that pushes failing deploys must
// not keep the limits of the plan it left.
func TestAFailedNewestDeployDoesNotKeepAnAppOutOfItsPlansLimits(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Standard, true)
	seedUnfinishedDeploy(t, svc.deploys.(*fakeDeployStore), app, apphost.DeployStatusFailed)
	deploysBefore := deployCount(svc, app)
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("the serving app must be capped: %d %v", bps, deny)
	}
	if got := deployCount(svc, app); got != deploysBefore {
		t.Errorf("the change made a deploy: %d, was %d", got, deploysBefore)
	}
}

// A first deploy that failed has nothing serving (its copies are stopped): nothing to patch.
func TestAFailedFirstDeployLeavesNothingToChange(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	plan := &switchPlan{tier: domain.Free}
	svc.SetPlanTiers(plan)
	svc.SetFreeLimits(limitsFor(plan, true))
	svc.limitPause = 0
	seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusFailed)
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusRunning
	setStoredApp(svc, stored)
	// A workload that still reads as uncapped, so only the missing served deploy can explain a skip.
	kube.AppWorkloads[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = &k8s.AppWorkload{}
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times with nothing serving", got)
	}
}

// monthlyCaps is a project's monthly egress state the test flips.
type monthlyCaps struct{ over atomic.Bool }

func (c *monthlyCaps) ProjectOverEgressCap(context.Context, string, time.Time) (bool, error) {
	return c.over.Load(), nil
}

func capTableFor(throttle int64) config.FreeLimitsConfig {
	table := testLimitsTable
	table.FreeCap = config.EgressCap{MonthlyBytes: 100, ThrottleBitsPerSecond: throttle}
	return table
}

// EXC-844: passing the monthly allowance throttles a running app in place, and a new month lifts it.
func TestAProjectOverItsMonthlyCapIsThrottledAndANewMonthLiftsIt(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	caps := &monthlyCaps{}
	svc.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), capTableFor(64_000), plan).WithEgressCaps(caps, time.Now))
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Fatalf("under the cap the plan rate stays: %d", bps)
	}
	caps.over.Store(true)
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 64_000 || !deny {
		t.Errorf("over the cap the app is throttled and keeps its other limits: %d %v", bps, deny)
	}
	if got := deployCount(svc, app); got != 1 {
		t.Errorf("a throttle is not a deploy: %d deploys", got)
	}
	caps.over.Store(false)
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Errorf("a new month restores the plan rate: %d", bps)
	}
}

type brokenCaps struct{}

func (brokenCaps) ProjectOverEgressCap(context.Context, string, time.Time) (bool, error) {
	return false, errors.New("db down")
}

// A cap state that cannot be read must not roll the app's pods one way or the other.
func TestTheSweeperLeavesAnAppAloneWhileItsCapStateCannotBeRead(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), capTableFor(64_000), plan).WithEgressCaps(brokenCaps{}, time.Now))
	before := kubeCallsWith(kube, "ApplyAppLimits:")
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != before {
		t.Errorf("limits were applied %d times while the cap state was unknown", got-before)
	}
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Errorf("the app must keep what it runs under: %d", bps)
	}
}

// EXC-844: the monthly cap runs on the sweeper's own leader, so a throttle it decides reaches the apps at once
// instead of waiting for another replica's ten-minute look.
func TestTheLimitHookRunsOnlyWhileLeadingAndItsSweepRequestIsActedOnAtOnce(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	caps := &monthlyCaps{}
	svc.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), capTableFor(64_000), plan).WithEgressCaps(caps, time.Now))
	svc.rolloutsResumed.Store(true)
	var calls atomic.Int32
	svc.SetLimitSweepHook(func(ctx context.Context) {
		if calls.Add(1) == 2 {
			caps.over.Store(true)
			svc.RequestFreeLimitsSweep(ctx)
		}
	})
	leader := &togglingLeader{}
	stop := svc.StartFreeLimitSweeper(context.Background(), leader, 5*time.Millisecond)
	defer stop()
	time.Sleep(60 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("a replica that is not leading ran the cap")
	}
	leader.leading.Store(true)
	waitUntil(t, "the throttle to reach the app", func() bool {
		bps, _ := appliedLimits(kube, app)
		return bps == 64_000
	})
}

type countingRuntimeLimiter struct{ passes atomic.Int32 }

func (c *countingRuntimeLimiter) EnforceRuntimeLimits(context.Context) { c.passes.Add(1) }

func TestEveryLimitsPassAlsoHoldsFunctionRuntimesToTheirPlan(t *testing.T) {
	svc, plan, _, _ := runningOn(t, domain.Free, true)
	limiter := &countingRuntimeLimiter{}
	svc.SetRuntimeLimiter(limiter)
	plan.set(domain.Standard)
	svc.EnforceFreeLimits(context.Background())
	if got := limiter.passes.Load(); got != 1 {
		t.Errorf("function runtimes were limited %d times in one pass, want 1", got)

	}
}

// A rollback that was refused leaves the failed deploy's copies serving. The route is rebuilt from
// what runs, not from the older deploy that last succeeded.
func TestARefusedRollbackKeepsTheRouteOfTheDeployThatIsLive(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Standard, true)
	live := seedUnfinishedDeploy(t, svc.deploys.(*fakeDeployStore), app, apphost.DeployStatusFailed)
	deploys := svc.deploys.(*fakeDeployStore)
	deploys.mu.Lock()
	for _, stored := range deploys.deploys {
		if stored.ID == live.ID {
			stored.Config.Port = app.Port + 1
		}
	}
	deploys.mu.Unlock()
	kube.SetLiveDeploy(testDeployNamespace, app.Name, live.ID)
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	got := kube.AppliedLimitsApp(testDeployNamespace, app.Name)
	if got == nil || got.Port != app.Port+1 {
		t.Errorf("route rebuilt from %+v, want the live deploy's port %d", got, app.Port+1)
	}
}

func TestAnAppWhoseLiveDeployIsUnknownIsLeftForTheNextPass(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Standard, true)
	kube.SetLiveDeploy(testDeployNamespace, app.Name, "dep-gone")
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times from a route that may not be what runs", got)
	}
}

type failingLiveDeploy struct{ AppRuntime }

func (failingLiveDeploy) LiveAppDeploy(context.Context, string, *apphost.App) (string, error) {
	return "", errors.New("api down")
}

func TestAnAppWhoseLiveDeployCannotBeReadIsLeftForTheNextPass(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Standard, true)
	svc.runtime = failingLiveDeploy{svc.runtime}
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("applied %d times without knowing what runs", got)
	}
}

func TestWithAppHostingOffTheLimitsSweepMayRunAtOnce(t *testing.T) {
	svc := NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{})
	if svc.RolloutsSettled() {
		t.Fatal("a new service has settled nothing")
	}
	svc.AppHostingOff()
	if !svc.RolloutsSettled() {
		t.Error("app hosting off means there are no deploys to wait for")
	}
}

func TestWithAppHostingOffAPassHoldsFunctionRuntimesAndLeavesAppsAlone(t *testing.T) {
	svc, plan, kube, _ := runningOn(t, domain.Standard, true)
	limiter := &countingRuntimeLimiter{}
	svc.SetRuntimeLimiter(limiter)
	svc.AppHostingOff()
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
	if got := kubeCallsWith(kube, "ApplyAppLimits:"); got != 0 {
		t.Errorf("an app was limited %d times with app hosting off", got)
	}
	if got := limiter.passes.Load(); got != 1 {
		t.Errorf("function runtimes were limited %d times, want 1", got)
	}
}

func TestWithAppHostingOffAnAppLeftRunningWithoutARuntimeDoesNotCrashAPass(t *testing.T) {
	svc, plan, _, _ := runningOn(t, domain.Standard, true)
	svc.runtime = nil
	svc.AppHostingOff()
	plan.set(domain.Free)
	svc.EnforceFreeLimits(context.Background())
}

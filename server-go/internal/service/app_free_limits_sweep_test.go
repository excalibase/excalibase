package service

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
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

// An app that is being deployed, or whose newest deploy is not the one that succeeded, is never
// touched: the deploy in flight carries the plan's limits itself.
func TestASweepNeverSupersedesADeployInFlight(t *testing.T) {
	for _, status := range []string{apphost.DeployStatusPending, apphost.DeployStatusRolling, apphost.DeployStatusFailed} {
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

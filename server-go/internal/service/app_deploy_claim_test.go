package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// replicaOf is a second control-plane replica over the same deploy table.
func replicaOf(first *AppDeployService, deploys *fakeDeployStore, app *apphost.App, name string) (*AppDeployService, *k8s.MockClient) {
	kube := k8s.NewMockClient()
	kube.Capacity = roomyCluster
	instances := fakestore.NewInstances()
	instances.Items[app.ProjectID] = &domain.DatabaseInstance{ProjectID: app.ProjectID, Namespace: testDeployNamespace}
	svc := NewAppDeployService(first.apps, deploys, kube, instances, nil, testDeployRender)
	svc.SetImageResolver(&stubResolver{digest: resolvedDigest})
	svc.SetPlanTiers(fixedPlan{tier: app.Tier})
	svc.SetNamespaceQuotaTiers(quotaTestTiers)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID(name)
	return svc, kube
}

// trackWatches counts the rollouts a replica waits for; hold, when set, keeps each waiting.
func trackWatches(kube *k8s.MockClient, hold chan struct{}) *atomic.Int32 {
	var watches atomic.Int32
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		watches.Add(1)
		if hold != nil {
			<-hold
		}
		return nil
	}
	return &watches
}

var errClaimDown = errors.New("platform database down")

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Two replicas that sweep together must not both watch one rollout.
func TestResumeRollouts_TwoReplicasSweepingTogetherWatchOneDeployOnce(t *testing.T) {
	app := sampleDeployApp()
	first, deploys, kubeA := newDeployTestService(t, app)
	first.async = func(f func()) { go f() }
	first.SetReplicaID("pod-a")
	second, kubeB := replicaOf(first, deploys, app, "pod-b")
	hold := make(chan struct{})
	watchesA, watchesB := trackWatches(kubeA, hold), trackWatches(kubeB, hold)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)

	if err := first.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return watchesA.Load()+watchesB.Load() >= 1 })
	time.Sleep(50 * time.Millisecond)
	close(hold)
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusSucceeded)
	if got := watchesA.Load() + watchesB.Load(); got != 1 {
		t.Fatalf("the rollout was watched by %d replicas, want 1", got)
	}
}

// When the watching replica's lease lapses, the next sweep of another replica takes the rollout over.
func TestResumeRollouts_AnotherReplicaTakesOverOnceTheLeaseLapses(t *testing.T) {
	app := sampleDeployApp()
	first, deploys, _ := newDeployTestService(t, app)
	first.SetReplicaID("pod-a")
	second, kubeB := replicaOf(first, deploys, app, "pod-b")
	watchesB := trackWatches(kubeB, nil)
	now := time.Now()
	deploys.now = func() time.Time { return now }
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.takeOver(deploy.ID, "pod-a", time.Minute)

	if err := second.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if watchesB.Load() != 0 {
		t.Fatal("a replica watched a rollout whose owner is alive")
	}
	now = now.Add(2 * time.Minute)
	if err := second.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusSucceeded)
	if watchesB.Load() != 1 {
		t.Fatal("the replica never took the rollout over")
	}
}

func TestResumeRollouts_ADeployTheStoreCannotClaimIsLeftAlone(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	watches := trackWatches(kube, nil)
	deploys.claimErr = errClaimDown
	seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if watches.Load() != 0 {
		t.Fatal("watched a rollout nobody could claim")
	}
}

// The command that is still running keeps its claim, however long it runs; a
// replica sweeping meanwhile leaves it alone (EXC-907).
func TestPreDeploy_ARunningCommandKeepsItsClaimSoNobodySettlesIt(t *testing.T) {
	app := appWithPreDeploy()
	first, deploys, kubeA := newDeployTestService(t, app)
	first.async = func(f func()) { go f() }
	first.SetReplicaID("pod-a")
	first.claimLease, first.claimRenew = 80*time.Millisecond, 10*time.Millisecond
	second, _ := replicaOf(first, deploys, app, "pod-b")
	running, finish := make(chan struct{}), make(chan struct{})
	kubeA.PreDeployFunc = func(context.Context, string, *k8s.AppWorkload, time.Duration) (k8s.PreDeployResult, error) {
		close(running)
		<-finish
		return k8s.PreDeployResult{}, nil
	}
	deploy, err := first.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-running
	time.Sleep(300 * time.Millisecond) // several lease lengths: only renewal keeps it
	if err := second.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusPending {
		t.Fatalf("the other replica settled a live run: status %s", got)
	}
	close(finish)
}

// A booting replica no longer assumes the run it finds is dead.
func TestPreDeploy_ABootingReplicaLeavesTheLiveRunOfAnotherReplica(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	deploy := seedPreDeployRun(t, deploys, app, time.Hour)
	deploys.takeOver(deploy.ID, "pod-a", time.Minute)
	stop := svc.StartRolloutSweeper(context.Background(), fakeLeader{leader: true}, time.Hour)
	defer stop()
	time.Sleep(50 * time.Millisecond)
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusPending {
		t.Errorf("a live run of another replica was settled at boot: %s", got)
	}
	if callIndex(kube.CallLog(), "ApplyAppWorkload:") >= 0 {
		t.Error("nothing is switched")
	}
}

// A replica that stalled past its lease finds the deploy taken; it stops watching.
func TestWatch_AReplicaThatLostItsClaimStopsWatching(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = time.Minute, 10*time.Millisecond
	waiting, cancelled := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	var closeCancelled sync.Once
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-ctx.Done()
		closeCancelled.Do(func() { close(cancelled) })
		return ctx.Err()
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	deploys.takeOver(deploy.ID, "pod-b", time.Minute)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the replica kept watching a rollout another replica owns")
	}
}

// A pause or delete on another replica supersedes the deploy in the database; this
// replica holds the only watch in memory, so it must stop when its renewal finds that.
func TestWatch_ADeploySupersededOnAnotherReplicaStopsThisReplicasWatch(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-b")
	svc.claimLease, svc.claimRenew = time.Minute, 10*time.Millisecond
	waiting, cancelled := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	var closeCancelled sync.Once
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-ctx.Done()
		closeCancelled.Do(func() { close(cancelled) })
		return ctx.Err()
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	deploys.supersedeUnfinished(app.ID) // what the pause on pod-a wrote
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch kept running for a deploy another replica's pause superseded")
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSuperseded {
		t.Fatalf("deploy: got %q, want it left superseded", got)
	}
}

func TestWatch_ADeployThatEndsReleasesItsClaim(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-a")
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusSucceeded)
	if owner := deploys.claimedBy(deploy.ID); owner != "" {
		t.Fatalf("a finished watch still holds the claim: %q", owner)
	}
}

// An owner that cannot renew (its pool is exhausted, the database is erroring)
// ends its own watch before the lease could lapse, so the replica that then
// takes the run over never works alongside it.
func TestWatch_AnOwnerWhoseRenewalsFailStopsItselfBeforeTheLeaseCouldLapse(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = 300*time.Millisecond, 20*time.Millisecond
	waiting := make(chan struct{})
	stopped := make(chan time.Time, 1)
	var once atomic.Bool
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-ctx.Done()
		stopped <- time.Now()
		return ctx.Err()
	}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	<-waiting
	deploys.setClaimErr(errClaimDown)
	select {
	case at := <-stopped:
		if silent := at.Sub(deploys.lastClaimSucceededAt()); silent >= svc.claimLease {
			t.Fatalf("the watch outlived its lease by running %s without a renewal (lease %s)", silent, svc.claimLease)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an owner that could not renew kept watching")
	}
}

// A run claimed before claims existed (a pod of the previous release) has no
// owner: it keeps the old time-based grace instead of being failed at once.
func TestResume_ARunNoReplicaEverClaimedKeepsTheOldGrace(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	young := seedPreDeployRun(t, deploys, app, time.Minute)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := deploys.getByID(young.ID).Status; got != apphost.DeployStatusPending {
		t.Fatalf("a run of an older pod, still inside its time, was settled: %s", got)
	}
	if deploys.claimedBy(young.ID) != "" {
		t.Fatal("a replica took a run it was bound to leave alone")
	}
}

func TestResume_ARunNoReplicaEverClaimedIsSettledOncePastItsGrace(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	old := seedPreDeployRun(t, deploys, app, time.Hour)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, old.ID, apphost.DeployStatusFailed)
}

// A replica that stops gives its claims up, so another takes the deploys at the
// next sweep rather than after the lease; its renewals do not take them back.
func TestReleaseClaims_GivesUpWhatThisReplicaHoldsAndDoesNotRenewAgain(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = time.Minute, 5*time.Millisecond
	svc.releaseWait = 20 * time.Millisecond
	waiting, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	var once atomic.Bool
	// the watch is stuck in the runtime and ignores its cancellation, as a real wait can for a moment
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-unblock
		return nil
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	if deploys.claimedBy(deploy.ID) != "pod-a" {
		t.Fatal("setup: the watch holds no claim")
	}
	svc.ReleaseClaims()
	if owner := deploys.claimedBy(deploy.ID); owner != "" {
		t.Fatalf("claim still held by %q after release", owner)
	}
	time.Sleep(60 * time.Millisecond) // many renewal ticks
	if owner := deploys.claimedBy(deploy.ID); owner != "" {
		t.Fatalf("a renewal took the claim back: %q", owner)
	}
}

// A live owner that fenced itself (it could not renew) must hand the deploy back even when
// its first release fails over the same broken connection: it keeps trying.
func TestWatch_AFencedOwnerKeepsRetryingItsReleaseUntilItWorks(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = 200*time.Millisecond, 10*time.Millisecond
	waiting := make(chan struct{})
	var once atomic.Bool
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	deploys.failNextReleases(3)
	deploys.setClaimErr(errClaimDown) // renewals fail: the owner fences itself
	waitFor(t, func() bool { return deploys.holder(deploy.ID) == "" })
}

// Shutdown stops each watch and lets it finish before the claim is given up: no
// write of the watch can land after the replica has said it let go.
func TestReleaseClaims_WaitsForTheWatchToWindDownBeforeItReleases(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	waiting := make(chan struct{})
	var once atomic.Bool
	var windDown atomic.Bool
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-ctx.Done()
		time.Sleep(80 * time.Millisecond) // finishing what it was doing
		windDown.Store(true)
		return ctx.Err()
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	svc.ReleaseClaims()
	if !windDown.Load() {
		t.Fatal("ReleaseClaims returned while the watch was still running")
	}
	if owner := deploys.claimedBy(deploy.ID); owner != "" {
		t.Fatalf("claim still held by %q", owner)
	}
}

func TestReleaseClaims_ABlockedWatchDoesNotHoldTheShutdownPastItsLimit(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.releaseWait = 50 * time.Millisecond
	waiting, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	var once atomic.Bool
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		<-unblock
		return nil
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	started := time.Now()
	svc.ReleaseClaims()
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("shutdown waited %s for a watch that never ends", took)
	}
	if owner := deploys.claimedBy(deploy.ID); owner != "" {
		t.Fatalf("a watch that would not stop kept its claim: %q", owner)
	}
}

func TestReleaseClaims_AStoppingReplicaTakesNoNewClaims(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	watches := trackWatches(kube, nil)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	svc.ReleaseClaims()
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if watches.Load() != 0 || deploys.claimedBy(deploy.ID) != "" {
		t.Fatalf("a stopping replica took a deploy: watches=%d owner=%q", watches.Load(), deploys.claimedBy(deploy.ID))
	}
}

// A fenced owner writes nothing more: the replica that took the deploy over owns its report.
func TestRollBack_AFencedOwnerNeverOverwritesTheReportOfTheReplicaThatTookOver(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	theirs := &apphost.DeployReport{Stage: apphost.StageRollout, LogTail: "written by the replica that took over"}
	deploys.UpdateReport(deploy.ID, theirs)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errClaimLost)

	svc.rollBackFailedRollout(ctx, deploy, errors.New("did not become healthy"), testDeployNamespace, "app-storefront", nil)

	got := deploys.getByID(deploy.ID)
	if got.Spec.Report == nil || got.Spec.Report.LogTail != theirs.LogTail {
		t.Fatalf("the fenced owner overwrote the report: %+v", got.Spec.Report)
	}
	if got.Status != apphost.DeployStatusRolling {
		t.Fatalf("the fenced owner ended the deploy: %s", got.Status)
	}
	if len(kube.RollBacks) != 0 {
		t.Fatal("the fenced owner rolled the app back")
	}
}

// fencedWatch is the context a watch runs in once it lost its claim.
func fencedWatch() (context.Context, func() bool) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errClaimLost)
	return ctx, func() bool { return fenced(ctx) }
}

// A fence that fires while the switch is under way ends the deploy's writes: the
// replica that took the deploy over decides how it ended.
func TestSwitch_AFencedOwnerNeverFailsTheDeployItLost(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	ctx, isFenced := fencedWatch()
	deploy.Fenced = isFenced
	before := deploys.getByID(deploy.ID).Spec.Report

	svc.switchUnderLease(ctx, deploy, func(context.Context) error { return context.Canceled }, testDeployNamespace, "app-storefront")

	got := deploys.getByID(deploy.ID)
	if got.Status != apphost.DeployStatusPending || got.FailureReason != "" {
		t.Fatalf("the fenced owner ended the deploy: %s %q", got.Status, got.FailureReason)
	}
	if got.Spec.Report != before && (got.Spec.Report == nil || got.Spec.Report.Stage != before.Stage) {
		t.Fatalf("the fenced owner rewrote the report: %+v", got.Spec.Report)
	}
}

func TestWrites_AFencedWatchChangesNothingInTheStore(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	_, isFenced := fencedWatch()
	deploy.Fenced = isFenced
	before := deploys.getByID(deploy.ID)

	svc.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	svc.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, LogTail: "from the fenced owner"})
	svc.finish(deploy, apphost.DeployStatusFailed, "from the fenced owner", apphost.StatusFailed)
	svc.fail(context.Background(), deploy, errors.New("from the fenced owner"), testDeployNamespace, "app-storefront")

	after := deploys.getByID(deploy.ID)
	if after.Status != before.Status || after.FailureReason != "" || after.Spec.Report.LogTail != before.Spec.Report.LogTail {
		t.Fatalf("a fenced watch wrote: status %s reason %q report %+v", after.Status, after.FailureReason, after.Spec.Report)
	}
	if status, recorded := deploys.appStatusRecorded(app.ID); recorded {
		t.Fatalf("a fenced watch changed the app's status to %q", status)
	}
}

func TestWrites_AWatchThatIsNotFencedStillWrites(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploy.Fenced = func() bool { return false }
	svc.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusRolling {
		t.Fatalf("status %s: a healthy watch could not write", got)
	}
}

// The rollback waits for the previous deploy to come back; a fence that fires in that wait ends
// the watch without the report it would have written over the new owner's.
func TestRollBack_AFenceDuringTheRestoreWaitWritesNoReport(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	theirs := &apphost.DeployReport{Stage: apphost.StageRollout, LogTail: "written by the replica that took over"}
	deploys.UpdateReport(deploy.ID, theirs)
	ctx, cancel := context.WithCancelCause(context.Background())
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		cancel(errClaimLost) // the claim is lost while the restored copies are awaited
		<-ctx.Done()
		return ctx.Err()
	}

	svc.rollBackFailedRollout(ctx, deploy, errors.New("did not become healthy"), testDeployNamespace, "app-storefront", nil)

	got := deploys.getByID(deploy.ID)
	if got.Spec.Report == nil || got.Spec.Report.LogTail != theirs.LogTail {
		t.Fatalf("the fenced owner overwrote the report: %+v", got.Spec.Report)
	}
	if got.Status != apphost.DeployStatusRolling {
		t.Fatalf("the fenced owner ended the deploy: %s", got.Status)
	}
	if len(kube.RollBacks) == 0 {
		t.Fatal("setup: the rollback never started, so the wait was not reached")
	}
}

// The release a fenced owner keeps retrying must not clear a claim this same replica
// took back since (it leads, and swept the deploy again).
func TestWatch_AFencedOwnersRetriedReleaseNeverClearsAClaimTakenBack(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = time.Minute, 10*time.Millisecond
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)

	fencedWatchSeq, ok := svc.claimWatch(deploy.ID)
	if !ok {
		t.Fatal("first claim refused")
	}
	deploys.failNextReleases(1)
	svc.releaseClaim(deploy.ID, fencedWatchSeq) // fails: a retry is now pending

	if _, ok := svc.claimWatch(deploy.ID); !ok { // this replica takes the deploy back
		t.Fatal("could not take the claim back")
	}
	time.Sleep(100 * time.Millisecond) // several retry ticks
	if owner := deploys.claimedBy(deploy.ID); owner != "pod-a" {
		t.Fatalf("the stale retry cleared the live claim: owner %q", owner)
	}
}

// End to end: the claim is lost while the pre-deploy switch is applying; the watch ends without
// ever marking the deploy failed.
func TestWatch_AnOwnerFencedMidSwitchNeverMarksTheDeployFailed(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }
	svc.SetReplicaID("pod-a")
	svc.claimLease, svc.claimRenew = 200*time.Millisecond, 10*time.Millisecond
	kube.PreDeployResult = k8s.PreDeployResult{}
	kube.ApplyAppWorkloadFunc = func(ctx context.Context, _ string, _ *k8s.AppWorkload) error {
		deploys.setClaimErr(errClaimDown) // renewals fail while the switch is applying
		<-ctx.Done()                      // the fence cancels the watch
		return ctx.Err()
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return deploys.holder(deploy.ID) == "" && deploys.lastClaimSucceededAt().Before(time.Now().Add(-time.Millisecond))
	})
	time.Sleep(50 * time.Millisecond)
	if got := deploys.getByID(deploy.ID); got.Status == apphost.DeployStatusFailed {
		t.Fatalf("the fenced owner marked the deploy failed: %q", got.FailureReason)
	}
}

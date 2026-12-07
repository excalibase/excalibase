package sitebuilds

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

// fakeDeploys answers each read of a deploy with the next of its statuses, then the last again.
type fakeDeploys struct {
	mu       sync.Mutex
	statuses []string
	reason   string
	reads    int
	asked    []string
	err      error
}

func (f *fakeDeploys) GetDeploy(_, appID, deployID string) (*apphost.Deploy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := apphost.DeployStatusSucceeded
	if len(f.statuses) > 0 {
		status = f.statuses[min(f.reads, len(f.statuses)-1)]
	}
	f.reads++
	f.asked = append(f.asked, appID+"/"+deployID)
	if f.err != nil {
		return nil, f.err
	}
	return &apphost.Deploy{ID: deployID, AppID: appID, Status: status, FailureReason: f.reason}, nil
}

func deployBed(t *testing.T, deploys *fakeDeploys) (*testBed, *fakeAppPreviews) {
	t.Helper()
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.service.apps.Deploys = deploys
	return bed, previews
}

// EXC-660: a preview is ready, and carries its link, only once its deploy is healthy.
func TestPreviewBuild_IsReadyOnlyAfterItsDeployIsHealthy(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusPending, apphost.DeployStatusRolling, apphost.DeployStatusSucceeded}}
	bed, previews := deployBed(t, deploys)
	openedBuild(t, bed, 70)
	bed.runAll()
	if deploys.reads < 3 {
		t.Fatalf("the preview went ready after %d reads of its deploy, before it was healthy", deploys.reads)
	}
	if previews.ready["pv-id-1"] != prCommit {
		t.Fatalf("ready = %v", previews.ready)
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusSuccess || statuses[0].Description != "Preview deployed" {
		t.Fatalf("statuses = %+v", statuses)
	}
	if want := "pv-id-1"; len(deploys.asked) == 0 || deploys.asked[0][:len(apphost.PreviewAppID(want))] != apphost.PreviewAppID(want) {
		t.Fatalf("the deploy was read as %v, want the preview's own app %s", deploys.asked, apphost.PreviewAppID(want))
	}
}

func TestPreviewBuild_ADeployThatFailsMakesThePreviewFailedWithItsReason(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusRolling, apphost.DeployStatusFailed}, reason: "web did not become ready within 10m0s"}
	bed, previews := deployBed(t, deploys)
	openedBuild(t, bed, 71)
	bed.runAll()
	if len(previews.ready) != 0 {
		t.Fatalf("a preview whose deploy failed went ready: %v", previews.ready)
	}
	if got := previews.failed["pv-id-1"]; got != "web did not become ready within 10m0s" {
		t.Fatalf("failed = %v", previews.failed)
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure || statuses[0].TargetURL != "" {
		t.Fatalf("statuses = %+v", statuses)
	}
}

// A newer push replaced this deploy: its own build decides the preview's fate, so this one says nothing.
func TestPreviewBuild_ASupersededDeployLeavesThePreviewToTheNewerBuild(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusSuperseded}}
	bed, previews := deployBed(t, deploys)
	openedBuild(t, bed, 72)
	bed.runAll()
	if len(previews.ready) != 0 || len(previews.failed) != 0 || len(bed.provider.postedStatuses()) != 0 {
		t.Fatalf("ready %v failed %v statuses %+v", previews.ready, previews.failed, bed.provider.postedStatuses())
	}
}

// A deploy nobody watches any more never ends: the preview is failed when the wait does, not left building.
func TestPreviewBuild_ADeployThatNeverEndsFailsThePreviewAtTheEndOfTheWait(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusRolling}}
	bed, previews := deployBed(t, deploys)
	bed.dispatcher.options.PreviewDeployWait = 30 * time.Millisecond
	openedBuild(t, bed, 73)
	bed.runAll()
	if len(previews.ready) != 0 || previews.failed["pv-id-1"] == "" {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
	if statuses := bed.provider.postedStatuses(); len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure {
		t.Fatalf("statuses = %+v", statuses)
	}
}

// A replica going down mid-wait leaves the preview building: its deploy is recorded on the build, and the next replica
// to start picks the wait up where it was.
func TestPreviewBuild_AShutdownDuringTheWaitLeavesThePreviewBuilding(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusRolling}}
	bed, previews := deployBed(t, deploys)
	openedBuild(t, bed, 74)
	done := make(chan struct{})
	go func() { bed.runAll(); close(done) }()
	for until := time.Now().Add(2 * time.Second); deploys.readCount() < 2 && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
	}
	bed.dispatcher.interruptOnce.Do(func() { close(bed.dispatcher.interrupted) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the wait ignored the shutdown")
	}
	if len(previews.failed) != 0 || len(previews.ready) != 0 || len(bed.provider.postedStatuses()) != 0 {
		t.Fatalf("a restart settled the preview: failed %v ready %v statuses %+v", previews.failed, previews.ready, bed.provider.postedStatuses())
	}
}

// restartedBed is a build whose wait was cut short by a restart: its deploy is recorded on the finished build, and a new
// dispatcher on the same store, with the deploy now reading as given, picks the preview up.
func restartedBed(t *testing.T, after *fakeDeploys) (*testBed, *fakeAppPreviews) {
	t.Helper()
	bed, previews := deployBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusRolling}})
	openedBuild(t, bed, 80)
	done := make(chan struct{})
	go func() { bed.runAll(); close(done) }()
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) {
		if bed.service.apps.Deploys.(*fakeDeploys).readCount() >= 2 {
			break
		}
	}
	bed.dispatcher.interruptOnce.Do(func() { close(bed.dispatcher.interrupted) })
	<-done
	bed.service.apps.Deploys = after
	bed.dispatcher = NewDispatcher(bed.service, bed.sites, DispatcherOptions{Holder: "replica-2", StatusPoll: time.Millisecond, ShutdownGrace: time.Second})
	bed.dispatcher.EnableApps(bed.apps, bed.publisher)
	return bed, previews
}

func TestResume_AHealthyDeployMakesTheWaitingPreviewReadyWithItsLink(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusRolling, apphost.DeployStatusSucceeded}})
	if resumed := bed.dispatcher.ResumePreviewDeploys(context.Background(), 0); resumed != 1 {
		t.Fatalf("resumed %d previews, want 1", resumed)
	}
	if previews.ready["pv-id-1"] != prCommit || len(previews.failed) != 0 {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
	if statuses := bed.provider.postedStatuses(); len(statuses) != 1 || statuses[0].State != gitprovider.StatusSuccess || statuses[0].Description != "Preview deployed" {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestResume_AFailedDeployFailsTheWaitingPreviewWithItsReason(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusFailed}, reason: "web did not become ready within 10m0s"})
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if previews.failed["pv-id-1"] != "web did not become ready within 10m0s" || len(previews.ready) != 0 {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
	if statuses := bed.provider.postedStatuses(); len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestResume_AReplacedDeployLeavesThePreviewAlone(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusSuperseded}})
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if len(previews.ready) != 0 || len(previews.failed) != 0 || len(bed.provider.postedStatuses()) != 0 {
		t.Fatalf("ready %v failed %v statuses %+v", previews.ready, previews.failed, bed.provider.postedStatuses())
	}
}

// The wait is counted from when the build finished, not from the restart.
func TestResume_TheDeadlineCountsFromTheOriginalStart(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusRolling}}
	bed, previews := restartedBed(t, deploys)
	bed.dispatcher.options.PreviewDeployWait = time.Hour
	long := time.Now().Add(-2 * time.Hour)
	bed.store.mu.Lock()
	for _, build := range bed.store.builds {
		build.FinishedAt = &long
	}
	bed.store.mu.Unlock()
	reads := deploys.readCount()
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if previews.failed["pv-id-1"] == "" || len(previews.ready) != 0 {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
	if deploys.readCount()-reads > 1 {
		t.Fatalf("the resumed wait polled %d times past a deadline already gone", deploys.readCount()-reads)
	}
}

// Two replicas that both finish the same wait: the one that loses the conditional update posts nothing.
func TestResume_APreviewAnotherReplicaAlreadySettledIsLeftAlone(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusSucceeded}})
	previews.readyErr = apppreviews.ErrNotBuilding
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if len(bed.provider.postedStatuses()) != 0 || len(previews.apiAccess) != 0 {
		t.Fatalf("a settled preview was finished twice: statuses %+v access %v", bed.provider.postedStatuses(), previews.apiAccess)
	}
	failing := &fakeDeploys{statuses: []string{apphost.DeployStatusFailed}, reason: "boom"}
	bed.service.apps.Deploys = failing
	previews.failBuildingErr = apppreviews.ErrNotBuilding
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if len(bed.provider.postedStatuses()) != 0 {
		t.Fatalf("a settled preview got a failure status: %+v", bed.provider.postedStatuses())
	}
}

// A build this replica is already waiting on is not waited on twice.
func TestResume_SkipsABuildThisReplicaIsAlreadyWaitingOn(t *testing.T) {
	bed, _ := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusSucceeded}})
	bed.store.mu.Lock()
	id := bed.store.builds[0].ID
	bed.store.mu.Unlock()
	bed.dispatcher.waiting.Store(id, true)
	if resumed := bed.dispatcher.ResumePreviewDeploys(context.Background(), 0); resumed != 0 {
		t.Fatalf("resumed %d, want 0", resumed)
	}
}

func (f *fakeDeploys) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// Without a way to read the deploy the preview is never called ready: it fails, and says so.
func TestPreviewBuild_WithNoWayToReadItsDeployThePreviewFails(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.service.apps.Deploys = nil
	openedBuild(t, bed, 75)
	bed.runAll()
	if len(previews.ready) != 0 || previews.failed["pv-id-1"] == "" {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
}

// Turning previews off stops new ones, not the deploy already running; the opt-ins narrow to what is allowed now.
func TestResume_APreviewSwitchedOffMeanwhileIsStillSettledAndItsLinkFollowsTheOptIns(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusSucceeded}})
	bed.store.mu.Lock()
	for _, build := range bed.store.builds {
		build.Preview.PublicLinks = true
	}
	bed.store.mu.Unlock()
	if err := bed.store.SaveAppPreviewMode(context.Background(), testProject, testApp, PreviewModeOff); err != nil {
		t.Fatal(err)
	}
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if previews.ready["pv-id-1"] != prCommit {
		t.Fatalf("ready = %v", previews.ready)
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].TargetURL != "" {
		t.Fatalf("a link the Admin has since withdrawn is on the commit: %+v", statuses)
	}
}

func TestResume_APrivateRepositoryGetsTheLinkOnTheCommit(t *testing.T) {
	bed, _ := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusSucceeded}})
	bed.provider.mu.Lock()
	bed.provider.repo.Private = true
	bed.provider.mu.Unlock()
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].TargetURL == "" {
		t.Fatalf("statuses = %+v", statuses)
	}
}

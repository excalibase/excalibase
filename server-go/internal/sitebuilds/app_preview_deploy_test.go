package sitebuilds

import (
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

// fakeDeploys answers each read of a deploy with the next of its statuses, then the last again.
type fakeDeploys struct {
	mu       sync.Mutex
	statuses []string
	reason   string
	reads    int
	asked    []string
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

// A replica going down mid-wait fails the preview rather than leaving it building for ever.
func TestPreviewBuild_AShutdownDuringTheWaitFailsThePreview(t *testing.T) {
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
	if previews.failed["pv-id-1"] == "" {
		t.Fatalf("failed = %v", previews.failed)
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

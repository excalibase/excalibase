package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func preparedDeploy(h *harness, deployID string) {
	h.t.Helper()
	opts := renderOptions()
	opts.DeployID = deployID
	workload := render(h.t, diskApp(), opts)
	workload.PreparedSwitch = true
	if err := h.rt.ApplyAppWorkload(context.Background(), testDB, workload); err != nil {
		h.t.Fatalf("apply %s: %v", deployID, err)
	}
}

func startedDiskHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, diskApp(), "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(diskApp(), "dep-1")
	return h
}

func indexOfCall(calls []string, wanted string) int {
	return slices.IndexFunc(calls, func(call string) bool { return len(call) >= len(wanted) && call[:len(wanted)] == wanted })
}

func TestPreparedSwitch_CreatesTheNewCopyBeforeTheOldOneStops(t *testing.T) {
	h := startedDiskHarness(t)
	before := len(h.engine.calls)
	preparedDeploy(h, "dep-2")
	calls := h.engine.calls[before:]
	oldName, newName := appContainerName(testProject, "app-01", "dep-1", 0), appContainerName(testProject, "app-01", "dep-2", 0)
	created, stopped, started := -1, -1, -1
	for i, call := range calls {
		switch {
		case created < 0 && len(call) > 6 && call[:6] == "create" && strings.Contains(call, newName):
			created = i
		case stopped < 0 && len(call) > 4 && call[:4] == "stop" && strings.Contains(call, oldName):
			stopped = i
		case started < 0 && len(call) > 5 && call[:5] == "start" && strings.Contains(call, newName):
			started = i
		}
	}
	if created < 0 || stopped < 0 || started < 0 {
		t.Fatalf("expected create, stop of the old and start of the new in %v", calls)
	}
	if !(created < stopped && stopped < started) {
		t.Errorf("order must be create new, stop old, start new: %v", calls)
	}
}

func TestPreparedSwitch_NeverRunsTwoWritersOnTheDisk(t *testing.T) {
	h := startedDiskHarness(t)
	preparedDeploy(h, "dep-2")
	if h.engine.mostWriters > 1 {
		t.Errorf("%d containers ran on the disk at once", h.engine.mostWriters)
	}
}

func TestPreparedSwitch_AFailedCreateLeavesTheOldCopyServing(t *testing.T) {
	h := startedDiskHarness(t)
	h.engine.failCreateFor = appContainerName(testProject, "app-01", "dep-2", 0)
	opts := renderOptions()
	opts.DeployID = "dep-2"
	workload := render(t, diskApp(), opts)
	workload.PreparedSwitch = true
	if err := h.rt.ApplyAppWorkload(context.Background(), testDB, workload); err == nil {
		t.Fatal("a copy that cannot be created must fail the apply")
	}
	if got := idsOf(h.engine, "app-01", "dep-1"); len(got) != 1 {
		t.Errorf("the old copy must still be there: %v", got)
	}
	if h.engine.countCalls("stop") != 0 {
		t.Errorf("the old copy must not have been stopped: %v", h.engine.calls)
	}
}

func TestUnpreparedSwitch_StopsTheOldCopyFirst(t *testing.T) {
	h := startedDiskHarness(t)
	before := len(h.engine.calls)
	h.deploy(diskApp(), "dep-2")
	calls := h.engine.calls[before:]
	if indexOfCall(calls, "stop ") < 0 || indexOfCall(calls, "stop ") > indexOfCall(calls, "create ") {
		t.Errorf("with the flag off the old copy stops before the new is created: %v", calls)
	}
}

// Podman's restart service starts a created container with a restart policy, so a reboot between creating the
// new copy and stopping the old would run two writers: on Podman the old copy stops before the new is created.
func TestPreparedSwitch_OnPodmanTheOldCopyStopsBeforeTheNewIsCreated(t *testing.T) {
	h := startedDiskHarness(t)
	h.engine.podman = true
	before := len(h.engine.calls)
	preparedDeploy(h, "dep-2")
	calls := h.engine.calls[before:]
	oldName, newName := appContainerName(testProject, "app-01", "dep-1", 0), appContainerName(testProject, "app-01", "dep-2", 0)
	stopped, created := -1, -1
	for i, call := range calls {
		switch {
		case stopped < 0 && strings.HasPrefix(call, "stop") && strings.Contains(call, oldName):
			stopped = i
		case created < 0 && strings.HasPrefix(call, "create") && strings.Contains(call, newName):
			created = i
		}
	}
	if stopped < 0 || created < 0 || stopped > created {
		t.Errorf("on Podman the old copy must be gone before the new one exists: %v", calls)
	}
	if h.engine.mostWriters > 1 {
		t.Errorf("%d containers ran on the disk at once", h.engine.mostWriters)
	}
}

func newCopyName(deployID string) string { return appContainerName(testProject, "app-01", deployID, 0) }

// routeDuringRollout starts the wait for dep-2 and reports the route and record once its copy has passed its first check.
func routeDuringRollout(t *testing.T, h *harness) (route string, pending bool) {
	t.Helper()
	h.rt.opts.MinReady = 400 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		done <- h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName("web"), "dep-2", 5*time.Second)
	}()
	time.Sleep(150 * time.Millisecond)
	route = h.route()
	record, _ := h.rt.loadRecord(testProject, "app-01")
	pending = record != nil && record.Pending != nil
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return route, pending
}

func TestPreparedSwitch_RoutesToTheNewCopyAsSoonAsItAnswersNotAfterTheSettlingTime(t *testing.T) {
	h := startedDiskHarness(t)
	preparedDeploy(h, "dep-2")
	route, pending := routeDuringRollout(t, h)
	if !strings.Contains(route, newCopyName("dep-2")) {
		t.Errorf("the old copy is gone: the route must already follow the new one: %s", route)
	}
	if !pending {
		t.Error("the deploy is still being watched until the copy has stayed healthy")
	}
}

func TestUnpreparedSwitch_RoutesOnlyAfterTheSettlingTime(t *testing.T) {
	h := startedDiskHarness(t)
	h.deploy(diskApp(), "dep-2")
	route, _ := routeDuringRollout(t, h)
	if strings.Contains(route, newCopyName("dep-2")) {
		t.Errorf("without the flag the route moves only when the rollout is done: %s", route)
	}
}

func TestPreparedSwitch_ACopyThatCrashesAfterItAnsweredStillFailsTheRollout(t *testing.T) {
	h := startedDiskHarness(t)
	h.rt.opts.MinReady = 300 * time.Millisecond
	preparedDeploy(h, "dep-2")
	done := make(chan error, 1)
	go func() {
		done <- h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName("web"), "dep-2", 400*time.Millisecond)
	}()
	time.Sleep(100 * time.Millisecond)
	h.engine.mu.Lock()
	h.engine.probeOK = func(*fakeContainer) bool { return false }
	h.engine.mu.Unlock()
	if err := <-done; err == nil {
		t.Fatal("a copy that stops answering inside the settling time is not healthy")
	}
}

func TestPreparedSwitch_DoesNotRouteToACopyThatHasNotAnswered(t *testing.T) {
	h := startedDiskHarness(t)
	h.rt.opts.MinReady = 50 * time.Millisecond
	preparedDeploy(h, "dep-2")
	var answering atomic.Bool
	h.engine.probeOK = func(*fakeContainer) bool { return answering.Load() }
	done := make(chan error, 1)
	go func() {
		done <- h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName("web"), "dep-2", 5*time.Second)
	}()
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(h.route(), newCopyName("dep-2")) {
		t.Error("the copy has not answered yet: nothing may be routed to it")
	}
	answering.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPreparedSwitch_ACopyRoutedEarlyThatThenFailsIsRolledBackToTheOldOneWithOneWriter(t *testing.T) {
	for _, podman := range []bool{false, true} {
		t.Run(fmt.Sprintf("podman=%v", podman), func(t *testing.T) {
			// On a clock of its own: the rollout's time passes only while everything waits, so the copy is
			// routed before the time is up however slowly this machine gets there.
			synctest.Test(t, func(t *testing.T) { testRoutedEarlyThenFailed(t, podman) })
		})
	}
}

func testRoutedEarlyThenFailed(t *testing.T, podman bool) {
	h := startedDiskHarness(t)
	h.engine.podman = podman
	app := diskApp()
	h.rt.opts.MinReady = 300 * time.Millisecond
	preparedDeploy(h, "dep-2")
	// The new copy answers until the route names it and never after, so it stops inside the settling time
	// however late this test's goroutine gets to run.
	var routedEarly atomic.Bool
	h.engine.probeOK = func(c *fakeContainer) bool {
		if c.name != newCopyName("dep-2") {
			return true
		}
		if strings.Contains(h.route(), c.name) {
			routedEarly.Store(true)
		}
		return !routedEarly.Load()
	}
	failed := make(chan error, 1)
	go func() {
		failed <- h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName(app.Name), "dep-2", 600*time.Millisecond)
	}()
	err := <-failed
	if !routedEarly.Load() {
		t.Fatalf("the copy was never probed once the route named it: not routed early, or no longer watched (rollout: %v)", err)
	}
	if !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("a copy that stops answering inside the settling time is not healthy: %v", err)
	}
	// The restored copy has no settling time to prove here: it settles at its first good check.
	h.rt.opts.MinReady = 0
	if err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-2", restoreOf(t, app, "dep-1")); err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	h.waitRestored(app, "dep-1")
	if got := idsOf(h.engine, "app-01", "dep-2"); len(got) != 0 {
		t.Errorf("failed copies left: %v", got)
	}
	if got := idsOf(h.engine, "app-01", "dep-1"); len(got) != 1 {
		t.Errorf("the previous deploy must be running again: %v", got)
	}
	if !strings.Contains(h.route(), newCopyName("dep-1")) || strings.Contains(h.route(), newCopyName("dep-2")) {
		t.Errorf("the route must follow the restored copy, not the failed one: %s", h.route())
	}
	if h.engine.mostWriters > 1 {
		t.Errorf("%d containers ran on the disk at once", h.engine.mostWriters)
	}
}

// versionCallsOfAPreparedApply is how many times one prepared apply reads the engine's version; the last
// read is the one that decides whether the new copy may be made before the old one stops.
func versionCallsOfAPreparedApply(t *testing.T) int {
	t.Helper()
	h := startedDiskHarness(t)
	before := h.engine.versionCalls
	preparedDeploy(h, "dep-2")
	return h.engine.versionCalls - before
}

func TestPreparedSwitch_AnEngineThatCannotSayWhatItIsFailsTheApplyBeforeAnythingChanges(t *testing.T) {
	calls := versionCallsOfAPreparedApply(t)
	// Exactly one read in a prepared apply, and it is canCreateBeforeStop's. A cache or a second read would
	// move the failure below to another call, so this fails first and the test must be rethought.
	if calls != 1 {
		t.Fatalf("a prepared apply reads the engine version %d times, want 1", calls)
	}
	h := startedDiskHarness(t)
	h.engine.failVersionOn = h.engine.versionCalls + calls // the last read of the apply
	before := len(h.engine.calls)
	opts := renderOptions()
	opts.DeployID = "dep-2"
	workload := render(t, diskApp(), opts)
	workload.PreparedSwitch = true
	err := h.rt.ApplyAppWorkload(context.Background(), testDB, workload)
	if err == nil || !strings.Contains(err.Error(), "engine's version") {
		t.Fatalf("err %v: an engine that cannot be identified must fail the apply, not pick a switch order", err)
	}
	old := idsOf(h.engine, "app-01", "dep-1")
	if len(old) != 1 {
		t.Fatalf("the old copy must still be there: %v", old)
	}
	if state := h.engine.containers[old[0]].state; state != "running" {
		t.Errorf("the old copy is %q, want running", state)
	}
	if got := idsOf(h.engine, "app-01", "dep-2"); len(got) != 0 {
		t.Errorf("a copy was made for a deploy that failed: %v", got)
	}
	if h.engine.countCalls("stop") != 0 {
		t.Errorf("the old copy was stopped: %v", h.engine.calls[before:])
	}
}

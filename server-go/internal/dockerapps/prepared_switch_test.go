package dockerapps

import (
	"context"
	"slices"
	"strings"
	"testing"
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

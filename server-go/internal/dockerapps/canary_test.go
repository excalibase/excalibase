package dockerapps

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// startedCanary is dep-1 serving from blue and dep-2 started as a canary in green, its copies ready and unrouted.
func startedCanary(t *testing.T) (*harness, *k8s.AppWorkload) {
	t.Helper()
	return startedCanaryWith(t, nil)
}

func startedCanaryWith(t *testing.T, mutate func(*Options)) (*harness, *k8s.AppWorkload) {
	t.Helper()
	h := newHarness(t, mutate)
	h.rollout(freeApp(), "dep-1")
	if err := h.rt.BeginCanary(context.Background(), testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatalf("begin: %v", err)
	}
	return h, h.startSlot("dep-2", k8s.SlotGreen)
}

func openedCanary(t *testing.T) (*harness, *k8s.AppWorkload) {
	t.Helper()
	return openedCanaryWith(t, nil)
}

func openedCanaryWith(t *testing.T, mutate func(*Options)) (*harness, *k8s.AppWorkload) {
	t.Helper()
	h, workload := startedCanaryWith(t, mutate)
	if err := h.rt.OpenCanary(context.Background(), testDB, "web", slotTestApp, "dep-2", k8s.SlotGreen, slotNow.Add(30*time.Minute)); err != nil {
		t.Fatalf("open: %v", err)
	}
	return h, workload
}

func TestCanary_AStartingCanaryTakesNoTraffic(t *testing.T) {
	h, _ := startedCanary(t)
	if !h.routedTo("dep-1") || h.routedTo("dep-2") {
		t.Fatalf("route %q: a starting canary is not routed", h.route())
	}
	state := h.state()
	if state.Canary != k8s.SlotGreen || state.CanaryPhase != k8s.CanaryStarting || state.Live != k8s.SlotBlue {
		t.Errorf("state %+v", state)
	}
}

func TestCanary_AnOpenCanaryIsRoutedBesideTheServingCopies(t *testing.T) {
	h, _ := openedCanary(t)
	route := h.route()
	if !h.routedTo("dep-1") || !strings.Contains(route, h.containerOf("dep-2").name+":8080") {
		t.Fatalf("route %q: both versions must be upstreams", route)
	}
	if strings.Count(route, "reverse_proxy ") != 1 {
		t.Errorf("route %q: one proxy shares the traffic", route)
	}
	state := h.state()
	if state.CanaryPhase != k8s.CanaryLive || state.Live != k8s.SlotBlue || state.Deploys[k8s.SlotGreen] != "dep-2" {
		t.Errorf("state %+v", state)
	}
}

func TestCanary_OpenRefusesAnotherDeployOrSlotOrACanaryNotStarted(t *testing.T) {
	h, _ := startedCanary(t)
	ctx := context.Background()
	if err := h.rt.OpenCanary(ctx, testDB, "web", slotTestApp, "dep-9", k8s.SlotGreen, slotNow); err == nil {
		t.Error("opened a canary for a deploy its copies do not run")
	}
	if err := h.rt.OpenCanary(ctx, testDB, "web", slotTestApp, "dep-2", k8s.SlotBlue, slotNow); err == nil {
		t.Error("opened the serving slot as a canary")
	}
	if err := h.rt.OpenCanary(ctx, testDB, "web", slotTestApp, "dep-2", k8s.SlotGreen, slotNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.OpenCanary(ctx, testDB, "web", slotTestApp, "dep-2", k8s.SlotGreen, slotNow.Add(2*time.Hour)); err == nil {
		t.Error("opened a canary that is already open, which would move its hold")
	}
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.OpenCanary(ctx, testDB, "web", slotTestApp, "dep-2", k8s.SlotGreen, slotNow); err == nil {
		t.Error("opened a canary nobody began")
	}
}

func TestCanary_CloseTakesTheCanaryOffTheRouteAndIsIdempotent(t *testing.T) {
	h, _ := openedCanary(t)
	ctx := context.Background()
	for range 2 {
		if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
			t.Fatal(err)
		}
	}
	if h.routedTo("dep-2") || !h.routedTo("dep-1") || h.state().Canary != "" {
		t.Errorf("route %q state %+v", h.route(), h.state())
	}
}

func TestCanary_DiscardRefusesALiveCanaryUntilItIsClosed(t *testing.T) {
	h, _ := openedCanary(t)
	ctx := context.Background()
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err == nil {
		t.Fatal("removed copies the route still sends traffic to")
	}
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatal(err)
	}
	h.rt.aliasWork.Wait()
	if h.containerOf("dep-2") != nil {
		t.Error("the canary's copies are still there once the drain passed")
	}
}

func TestCanary_AClosedCanarysCopiesWaitOutTheDrainBeforeTheyAreRemoved(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = time.Hour })
	ctx := context.Background()
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatalf("discard during the drain: %v", err)
	}
	if h.containerOf("dep-2") == nil {
		t.Fatal("the canary's copies were removed while the edge may still send them requests")
	}
	if h.routedTo("dep-2") {
		t.Errorf("route %q still names the closed canary", h.route())
	}
}

func TestCanary_ADrainedSlotTakenByANewCanaryIsNotRemoved(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = time.Hour })
	ctx := context.Background()
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.BeginCanary(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatalf("begin again: %v", err)
	}
	// What the drain does when it fires, read from the record then: the slot is a canary's again.
	if err := h.rt.removeDrained(ctx, testProject, slotTestApp, slotGreen); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-2") == nil {
		t.Error("the drain removed copies of a slot a new canary had taken")
	}
}

func TestCanary_TheDrainRemovesAnIdleSlotWhenItFires(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = time.Hour })
	ctx := context.Background()
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.removeDrained(ctx, testProject, slotTestApp, slotGreen); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-2") != nil || !h.routedTo("dep-1") {
		t.Errorf("the idle slot's copies are still there, or the serving ones lost their route: %q", h.route())
	}
}

func TestCanary_TheSharedRouteDropsACopyThatStopsAnswering(t *testing.T) {
	h, _ := openedCanary(t)
	route := h.route()
	for _, want := range []string{"lb_try_duration ", "lb_retry_match "} {
		if !strings.Contains(route, want) {
			t.Errorf("route %q has no %q: a crashed canary fails its share of requests until the next sweep", route, strings.TrimSpace(want))
		}
	}
	// One request that makes a copy drop its connection, tried on each in turn, would take the whole app out.
	for _, never := range []string{"fail_duration", "max_fails"} {
		if strings.Contains(route, never) {
			t.Errorf("route %q has %q: the app's own copies would be taken out of its route", route, never)
		}
	}
	if err := h.rt.CloseCanary(context.Background(), testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.route(), "lb_") {
		t.Errorf("route %q: a route with no canary keeps its plain form", h.route())
	}
}

func TestCanary_TheStandbySweepsLeaveACanaryAlone(t *testing.T) {
	h, _ := openedCanary(t)
	ctx := context.Background()
	if err := h.rt.MarkStandby(ctx, testDB, "web", slotTestApp, k8s.SlotGreen, slotNow); err == nil {
		t.Error("gave the canary a standby stop time")
	}
	if stamped, err := h.rt.StampUnmarkedStandbys(ctx, testDB, slotNow, time.Minute); err != nil || stamped != 0 {
		t.Errorf("stamped %d (%v): a canary is not a standby", stamped, err)
	}
	// A stop time written for the slot by an older platform, or a crash mid-write, still ends nothing.
	if err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Standby = withStop(record.Standby, slotGreen, slotStop{Until: slotNow})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if retired, err := h.rt.RetireExpiredStandbys(ctx, testDB, slotNow.Add(time.Hour)); err != nil || retired != 0 || h.containerOf("dep-2") == nil {
		t.Errorf("retired %d (%v): the canary's copies must stay", retired, err)
	}
}

func TestCanary_CanariesListsItsStateAndANotRunningCopyAsAProblem(t *testing.T) {
	h, _ := openedCanary(t)
	list, err := h.rt.Canaries(context.Background(), testDB, slotNow)
	if err != nil || len(list) != 1 {
		t.Fatalf("list %+v %v", list, err)
	}
	info := list[0]
	if info.AppID != slotTestApp || info.Slot != k8s.SlotGreen || info.Phase != k8s.CanaryLive || info.DeployID != "dep-2" ||
		!info.Until.Equal(slotNow.Add(30*time.Minute)) || info.Problem != "" {
		t.Fatalf("info %+v", info)
	}
	h.containerOf("dep-2").state = "exited"
	list, _ = h.rt.Canaries(context.Background(), testDB, slotNow)
	if len(list) != 1 || list[0].Problem == "" {
		t.Errorf("list %+v: a canary copy that stopped is a problem", list)
	}
}

func TestCanary_PromoteGrowsTheSlotUnroutedThenFlipsAndForgetsTheCanary(t *testing.T) {
	h, workload := openedCanary(t)
	ctx := context.Background()
	grown := slotWorkloadOf(t, "dep-2", k8s.SlotGreen, 2)
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, k8s.CanaryScale{DeployID: "dep-2", Slot: k8s.SlotGreen, Replicas: 2, Workload: grown}); err != nil {
		t.Fatalf("scale: %v", err)
	}
	if err := h.rt.WaitForAppRollout(ctx, testDB, grown.Deployment.Name, "dep-2", time.Second); err != nil {
		t.Fatalf("wait: %v", err)
	}
	copies := 0
	for _, c := range h.engine.appContainers(slotTestApp) {
		if c.config.Labels[labelDeploy] == "dep-2" {
			copies++
			if strings.Contains(h.route(), c.name+":8080") != (c.config.Labels[labelReplica] == "0") {
				t.Errorf("route %q: only the canary's own copy is routed until the flip", h.route())
			}
		}
	}
	if copies != 2 {
		t.Fatalf("%d copies of dep-2, want 2", copies)
	}
	if err := h.rt.FlipAppSlot(ctx, testDB, grown, k8s.SlotGreen, slotNow.Add(15*time.Minute)); err != nil {
		t.Fatalf("flip: %v", err)
	}
	if h.routedTo("dep-1") || h.state().Canary != "" || h.state().Live != k8s.SlotGreen {
		t.Errorf("route %q state %+v", h.route(), h.state())
	}
	_ = workload
}

func TestCanary_ScaleBackRemovesTheExtraCopiesOnly(t *testing.T) {
	h, _ := openedCanary(t)
	ctx := context.Background()
	grown := slotWorkloadOf(t, "dep-2", k8s.SlotGreen, 2)
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, k8s.CanaryScale{DeployID: "dep-2", Slot: k8s.SlotGreen, Replicas: 2, Workload: grown}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, k8s.CanaryScale{DeployID: "dep-2", Slot: k8s.SlotGreen, Replicas: 1, Workload: grown}); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, c := range h.engine.appContainers(slotTestApp) {
		if c.config.Labels[labelDeploy] == "dep-2" {
			left = append(left, c.config.Labels[labelReplica])
		}
	}
	if len(left) != 1 || left[0] != "0" || !strings.Contains(h.route(), h.containerOf("dep-2").name) {
		t.Errorf("left %v route %q", left, h.route())
	}
}

func TestCanary_ScaleRefusesAnotherDeploy(t *testing.T) {
	h, _ := openedCanary(t)
	if err := h.rt.ScaleCanary(context.Background(), testDB, "web", slotTestApp, k8s.CanaryScale{DeployID: "dep-9", Slot: k8s.SlotGreen, Replicas: 2, Workload: slotWorkloadOf(t, "dep-9", k8s.SlotGreen, 2)}); err == nil {
		t.Error("scaled a canary for another deploy")
	}
}

func slotWorkloadOf(t *testing.T, deployID string, slot k8s.AppSlot, replicas int) *k8s.AppWorkload {
	t.Helper()
	app := testApp()
	app.Replicas = replicas
	opts := renderOptions()
	opts.DeployID = deployID
	inSlot, err := render(t, app, opts).IntoSlot(slot)
	if err != nil {
		t.Fatal(err)
	}
	return inSlot
}

func TestCanary_ADeployRightAfterACloseLetsItsCopiesDrain(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = time.Hour })
	ctx := context.Background()
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := h.rt.ApplyAppSlot(short, testDB, slotWorkloadOf(t, "dep-3", k8s.SlotGreen, 1)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("apply during the drain: %v, want it to wait", err)
	}
	if h.containerOf("dep-2") == nil {
		t.Fatal("a new deploy cut copies the edge may still send requests to")
	}
	h.rt.opts.AliasDrain = 0
	if err := h.rt.ApplyAppSlot(ctx, testDB, slotWorkloadOf(t, "dep-3", k8s.SlotGreen, 1)); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-2") != nil || h.containerOf("dep-3") == nil {
		t.Error("once drained, the slot is the new deploy's")
	}
}

func TestCanary_TheDrainRemovesOnlyTheClosedCanarysCopies(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = 0 })
	ctx := context.Background()
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ApplyAppSlot(ctx, testDB, slotWorkloadOf(t, "dep-3", k8s.SlotGreen, 1)); err != nil {
		t.Fatal(err)
	}
	// The drain read the record before the new deploy marked the slot as its own.
	if err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Pending = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.removeDrained(ctx, testProject, slotTestApp, slotGreen); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-3") == nil {
		t.Error("the drain removed a newer deploy's copies")
	}
}

func scaledTo(deployID string, replicas int32, workload *k8s.AppWorkload) k8s.CanaryScale {
	return k8s.CanaryScale{DeployID: deployID, Slot: k8s.SlotGreen, Replicas: replicas, Workload: workload}
}

// The canary's version is the image its copies run: pulling could be refused, or bring what the tag names by now.
func TestCanary_ScalePullsNothing(t *testing.T) {
	for name, replicas := range map[string]int{"no copy is needed": 1, "copies are made": 3} {
		t.Run(name, func(t *testing.T) {
			h, _ := openedCanary(t)
			running := h.containerOf("dep-2").config.Image
			h.engine.pullErr[running] = "denied"
			err := h.rt.ScaleCanary(context.Background(), testDB, "web", slotTestApp, scaledTo("dep-2", int32(replicas), slotWorkloadOf(t, "dep-2", k8s.SlotGreen, replicas)))
			if err != nil {
				t.Fatal(err)
			}
			copies := mustList(t, h, "dep-2")
			if len(copies) != replicas {
				t.Errorf("%d copies, want %d", len(copies), replicas)
			}
			for _, c := range copies {
				if c.ImageID != fakeImageID(running) {
					t.Errorf("copy runs %q, the canary %q", c.Image, running)
				}
			}
		})
	}
}

func TestCanary_ScaleRefusesACanaryWithNoCopyToTakeTheImageFrom(t *testing.T) {
	h, _ := openedCanary(t)
	if err := h.rt.retire(context.Background(), mustList(t, h, "dep-2")); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ScaleCanary(context.Background(), testDB, "web", slotTestApp, scaledTo("dep-2", 2, slotWorkloadOf(t, "dep-2", k8s.SlotGreen, 2))); err == nil {
		t.Error("made copies of an image nothing runs")
	}
}

func mustList(t *testing.T, h *harness, deployID string) []container.Summary {
	t.Helper()
	list, err := h.rt.listApps(context.Background(), labelDeploy, deployID)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (h *harness) pending() *pendingDeploy {
	h.t.Helper()
	record, err := h.rt.recordNow(testProject, slotTestApp)
	if err != nil {
		h.t.Fatal(err)
	}
	return record.Pending
}

func TestCanary_AnAbortMidPromoteRemovesEveryCopy(t *testing.T) {
	h, _ := openedCanaryWith(t, func(o *Options) { o.AliasDrain = 100 * time.Millisecond })
	ctx := context.Background()
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, scaledTo("dep-2", 3, slotWorkloadOf(t, "dep-2", k8s.SlotGreen, 3))); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.CloseCanary(ctx, testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatal(err)
	}
	h.rt.aliasWork.Wait()
	if left := mustList(t, h, "dep-2"); len(left) != 0 {
		t.Errorf("%d copies of the aborted canary still run", len(left))
	}
	if pending := h.pending(); pending != nil {
		t.Errorf("pending %+v: the app's name is never moved while a deploy is under way", pending)
	}
}

func TestCanary_AScaleBackWithNothingToRemoveLeavesNoDeployUnderWay(t *testing.T) {
	h, _ := openedCanary(t)
	ctx := context.Background()
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, scaledTo("dep-2", 1, slotWorkloadOf(t, "dep-2", k8s.SlotGreen, 1))); err != nil {
		t.Fatal(err)
	}
	if h.pending() == nil {
		t.Fatal("a promote waits on the deploy under way, copies or none to make")
	}
	if err := h.rt.ScaleCanary(ctx, testDB, "web", slotTestApp, scaledTo("dep-2", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if pending := h.pending(); pending != nil || len(mustList(t, h, "dep-2")) != 1 {
		t.Errorf("pending %+v", pending)
	}
}

func TestCanary_ACloseLeavesAnotherSlotsDeployUnderWay(t *testing.T) {
	h, _ := openedCanary(t)
	if err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Pending = &pendingDeploy{Deploy: "dep-3"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.CloseCanary(context.Background(), testDB, "web", slotTestApp); err != nil {
		t.Fatal(err)
	}
	if h.pending() == nil {
		t.Error("the close forgot a deploy that is not the canary's")
	}
}

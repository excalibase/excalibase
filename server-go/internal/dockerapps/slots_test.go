package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const slotTestApp = "app-01"

var slotNow = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func slotWorkload(t *testing.T, deployID string, slot k8s.AppSlot) *k8s.AppWorkload {
	t.Helper()
	opts := renderOptions()
	opts.DeployID = deployID
	inSlot, err := render(t, freeApp(), opts).IntoSlot(slot)
	if err != nil {
		t.Fatal(err)
	}
	return inSlot
}

// startSlot applies deployID into slot beside the serving copies and waits for its copies to be ready.
func (h *harness) startSlot(deployID string, slot k8s.AppSlot) *k8s.AppWorkload {
	h.t.Helper()
	workload := slotWorkload(h.t, deployID, slot)
	if err := h.rt.ApplyAppSlot(context.Background(), testDB, workload); err != nil {
		h.t.Fatalf("apply %s in %s: %v", deployID, slot, err)
	}
	if err := h.rt.WaitForAppRollout(context.Background(), testDB, workload.Deployment.Name, deployID, time.Second); err != nil {
		h.t.Fatalf("wait for %s: %v", deployID, err)
	}
	return workload
}

func (h *harness) state() k8s.AppSlotState {
	h.t.Helper()
	state, err := h.rt.AppSlotState(context.Background(), testDB, freeApp())
	if err != nil {
		h.t.Fatal(err)
	}
	return state
}

func (h *harness) containerOf(deployID string) *fakeContainer {
	h.t.Helper()
	for _, c := range h.engine.appContainers(slotTestApp) {
		if c.config.Labels[labelDeploy] == deployID {
			return c
		}
	}
	return nil
}

func (h *harness) routedTo(deployID string) bool {
	c := h.containerOf(deployID)
	return c != nil && strings.Contains(h.route(), "reverse_proxy "+c.name+":8080")
}

// servedBlueGreen is the state after a blue-green deploy: dep-1 warm in blue, dep-2 serving from green.
func servedBlueGreen(t *testing.T, until time.Time) (*harness, *k8s.AppWorkload) {
	t.Helper()
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	workload := h.startSlot("dep-2", k8s.SlotGreen)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	return h, workload
}

func TestSlotState_AnAppThatNeverUsedSlotsServesFromBlue(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	state := h.state()
	if state.Live != k8s.SlotBlue || state.Deploys[k8s.SlotBlue] != "dep-1" || len(state.Deploys) != 1 {
		t.Fatalf("state %+v", state)
	}
	if err := h.rt.AdoptBlueSlot(context.Background(), testDB, freeApp(), time.Second); err != nil {
		t.Fatalf("adopting blue needs no restart: %v", err)
	}
}

func TestApplyAppSlot_RunsBesideTheServingCopyAndLeavesTheRoute(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.startSlot("dep-2", k8s.SlotGreen)

	old, fresh := h.containerOf("dep-1"), h.containerOf("dep-2")
	if old == nil || fresh == nil || old.state != "running" || fresh.state != "running" {
		t.Fatalf("both versions run: old %+v new %+v", old, fresh)
	}
	if fresh.config.Labels[labelSlot] != "green" {
		t.Errorf("the new copy carries its slot: %v", fresh.config.Labels)
	}
	if !h.routedTo("dep-1") || h.routedTo("dep-2") {
		t.Fatalf("the edge keeps serving the old version until the flip:\n%s", h.route())
	}
	state := h.state()
	if state.Live != k8s.SlotBlue || state.Deploys[k8s.SlotBlue] != "dep-1" || state.Deploys[k8s.SlotGreen] != "dep-2" {
		t.Fatalf("state %+v", state)
	}
}

func TestApplyAppSlot_RefusesAnAppWithADiskAndTheServingSlot(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	if err := h.rt.ApplyAppSlot(context.Background(), testDB, slotWorkload(t, "dep-2", k8s.SlotBlue)); err == nil {
		t.Error("the slot that serves cannot be written")
	}
	opts := renderOptions()
	opts.DeployID = "dep-3"
	disk := render(t, diskApp(), opts)
	if err := h.rt.ApplyAppSlot(context.Background(), testDB, disk); err == nil {
		t.Error("an app with a disk has one writer and cannot run in two slots")
	}
}

func TestFlipAppSlot_MovesTheRouteInOneWriteAndKeepsTheOldCopyRunning(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	if !h.routedTo("dep-2") || h.routedTo("dep-1") {
		t.Fatalf("the edge serves the new version only:\n%s", h.route())
	}
	if old := h.containerOf("dep-1"); old == nil || old.state != "running" {
		t.Fatalf("the old copy stays warm: %+v", old)
	}
	if h.engine.countCalls("stop") != 0 || h.engine.countCalls("remove excalibase-app") != 0 {
		t.Errorf("a flip stops and removes nothing: %v", h.engine.calls)
	}
	if state := h.state(); state.Live != k8s.SlotGreen || state.Deploys[k8s.SlotBlue] != "dep-1" {
		t.Fatalf("state %+v", state)
	}
}

func TestFlipAppSlot_BackToTheWarmCopyNeedsNoNewContainer(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	created := h.engine.countCalls("create")
	if err := h.rt.FlipAppSlot(context.Background(), testDB, slotWorkload(t, "dep-1", k8s.SlotBlue), k8s.SlotBlue, slotNow.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !h.routedTo("dep-1") || h.routedTo("dep-2") {
		t.Fatalf("the edge is back on the old version:\n%s", h.route())
	}
	if h.engine.countCalls("create") != created || h.engine.countCalls("stop") != 0 {
		t.Errorf("a switch back creates and stops nothing: %v", h.engine.calls)
	}
	if state := h.state(); state.Live != k8s.SlotBlue || state.Deploys[k8s.SlotGreen] != "dep-2" {
		t.Fatalf("state %+v", state)
	}
}

func TestFlipAppSlot_RefusesCopiesThatAreGoneOrRunAnotherVersion(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	workload := slotWorkload(t, "dep-2", k8s.SlotGreen)
	err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, slotNow)
	if !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("a slot with no copies cannot take traffic: %v", err)
	}
	h.startSlot("dep-2", k8s.SlotGreen)
	h.containerOf("dep-2").state = "exited"
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, slotNow); !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("copies that are not running cannot take traffic: %v", err)
	}
	h.containerOf("dep-2").state = "running"
	other := slotWorkload(t, "dep-9", k8s.SlotGreen)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, other, k8s.SlotGreen, slotNow); !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("copies of another version cannot take traffic: %v", err)
	}
	if !h.routedTo("dep-1") || h.state().Live != k8s.SlotBlue {
		t.Fatalf("a refused flip moves nothing:\n%s", h.route())
	}
}

func TestFlipAppSlot_RefusesACopyThatDoesNotAnswerItsProbe(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	workload := h.startSlot("dep-2", k8s.SlotGreen)
	h.engine.probeOK = func(c *fakeContainer) bool { return c.config.Labels[labelDeploy] != "dep-2" }
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, slotNow); !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("a copy that fails its probe cannot take traffic: %v", err)
	}
}

func TestRetireExpiredStandbys_StopsAndRemovesTheOldCopyAtTheEndOfTheWindow(t *testing.T) {
	until := slotNow.Add(15 * time.Minute)
	h, _ := servedBlueGreen(t, until)
	ctx := context.Background()
	stopped, err := h.rt.RetireExpiredStandbys(ctx, testDB, until.Add(-time.Second))
	if err != nil || stopped != 0 || h.containerOf("dep-1") == nil {
		t.Fatalf("inside the window nothing stops: %d %v", stopped, err)
	}
	stopped, err = h.rt.RetireExpiredStandbys(ctx, testDB, until)
	if err != nil || stopped != 1 {
		t.Fatalf("at the end of the window the old copy is retired: %d %v", stopped, err)
	}
	if h.containerOf("dep-1") != nil {
		t.Error("the old copy is stopped and removed, not left stopped")
	}
	if h.containerOf("dep-2") == nil || h.containerOf("dep-2").state != "running" || !h.routedTo("dep-2") {
		t.Fatalf("the serving copy is untouched:\n%s", h.route())
	}
	if again, _ := h.rt.RetireExpiredStandbys(ctx, testDB, until.Add(time.Hour)); again != 0 {
		t.Errorf("a retired standby is not retired twice: %d", again)
	}
}

func TestRetireExpiredStandbys_ASwitchBackEndsTheWindowOfTheCopyThatServesNow(t *testing.T) {
	until := slotNow.Add(15 * time.Minute)
	h, _ := servedBlueGreen(t, until)
	back := slotWorkload(t, "dep-1", k8s.SlotBlue)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, back, k8s.SlotBlue, until); err != nil {
		t.Fatal(err)
	}
	stopped, err := h.rt.RetireExpiredStandbys(context.Background(), testDB, until.Add(time.Minute))
	if err != nil || stopped != 1 {
		t.Fatalf("the version switched away from is retired at the same time as it would have been: %d %v", stopped, err)
	}
	if h.containerOf("dep-2") != nil || h.containerOf("dep-1") == nil || !h.routedTo("dep-1") {
		t.Fatalf("only the version that stopped serving goes:\n%s", h.route())
	}
}

func TestRetireExpiredStandbys_AfterAProvisioningRestart(t *testing.T) {
	until := slotNow.Add(15 * time.Minute)
	h, _ := servedBlueGreen(t, until)
	restarted, err := New(h.engine, testOptions(h.dir))
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := restarted.RetireExpiredStandbys(context.Background(), testDB, until.Add(time.Second))
	if err != nil || stopped != 1 || h.containerOf("dep-1") != nil {
		t.Fatalf("the window is on disk, so a new process still ends it: %d %v", stopped, err)
	}
}

func TestRetireExpiredStandbys_NeverTouchesTheSlotThatServes(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Standby = map[string]slotStop{"green": {Until: slotNow.Add(-time.Hour)}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := h.rt.RetireExpiredStandbys(context.Background(), testDB, slotNow.Add(2*time.Hour))
	if err != nil || stopped != 0 || h.containerOf("dep-2") == nil {
		t.Fatalf("a stop time on the serving slot is never acted on: %d %v", stopped, err)
	}
}

func TestRetireExpiredStandbys_FinishesARetireThatWasCutShort(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	old := h.containerOf("dep-1")
	err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Standby = map[string]slotStop{"blue": {Until: slotNow.Add(time.Hour), Retiring: true, Retire: []string{old.name}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	flip := slotWorkload(t, "dep-1", k8s.SlotBlue)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, flip, k8s.SlotBlue, slotNow); !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("a slot being retired cannot take traffic: %v", err)
	}
	if stopped, err := h.rt.RetireExpiredStandbys(context.Background(), testDB, time.Now()); err != nil || stopped != 1 {
		t.Fatalf("the sweep finishes it whatever the time: %d %v", stopped, err)
	}
	if h.containerOf("dep-1") != nil {
		t.Error("the copy being retired is removed")
	}
}

func TestMarkStandby_RefusesTheSlotThatServes(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	err := h.rt.MarkStandby(context.Background(), testDB, "web", slotTestApp, k8s.SlotGreen, slotNow)
	if err == nil {
		t.Fatal("the serving slot cannot be given a time to stop")
	}
	if err := h.rt.MarkStandby(context.Background(), testDB, "web", slotTestApp, k8s.SlotBlue, slotNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if stopped, _ := h.rt.RetireExpiredStandbys(context.Background(), testDB, slotNow.Add(2*time.Minute)); stopped != 1 {
		t.Errorf("the stop time that was written is the one acted on: %d", stopped)
	}
}

func TestStampUnmarkedStandbys_GivesAWarmSlotWithNoTimeTheWindow(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.startSlot("dep-2", k8s.SlotGreen)
	ctx := context.Background()
	stamped, err := h.rt.StampUnmarkedStandbys(ctx, testDB, slotNow, 15*time.Minute)
	if err != nil || stamped != 1 {
		t.Fatalf("the idle slot gets a time: %d %v", stamped, err)
	}
	if again, _ := h.rt.StampUnmarkedStandbys(ctx, testDB, slotNow, time.Hour); again != 0 {
		t.Errorf("a slot that has a time keeps it: %d", again)
	}
	if stopped, _ := h.rt.RetireExpiredStandbys(ctx, testDB, slotNow.Add(14*time.Minute)); stopped != 0 {
		t.Errorf("not before the window: %d", stopped)
	}
	if stopped, _ := h.rt.RetireExpiredStandbys(ctx, testDB, slotNow.Add(15*time.Minute)); stopped != 1 || h.containerOf("dep-2") != nil {
		t.Errorf("at the window the unmarked copies are gone: %d", stopped)
	}
	if h.containerOf("dep-1") == nil || !h.routedTo("dep-1") {
		t.Fatal("what serves is never stamped")
	}
}

func TestApplyAppSlot_ReplacesTheWarmCopiesOfAnEarlierVersion(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	h.startSlot("dep-3", k8s.SlotBlue)
	if h.containerOf("dep-1") != nil {
		t.Error("the idle slot holds one version: the earlier warm copy is replaced")
	}
	if h.containerOf("dep-3") == nil || !h.routedTo("dep-2") {
		t.Fatalf("dep-2 keeps serving while dep-3 starts:\n%s", h.route())
	}
	if state := h.state(); state.Live != k8s.SlotGreen || state.Deploys[k8s.SlotBlue] != "dep-3" {
		t.Fatalf("state %+v", state)
	}
}

func TestDiscardAppSlot_RemovesAnIdleSlotAndRefusesTheServingOne(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.startSlot("dep-2", k8s.SlotGreen)
	ctx := context.Background()
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotBlue); err == nil {
		t.Fatal("the slot that serves cannot be discarded")
	}
	if err := h.rt.DiscardAppSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-2") != nil || h.containerOf("dep-1") == nil || !h.routedTo("dep-1") {
		t.Fatalf("only the idle slot goes:\n%s", h.route())
	}
	if state := h.state(); len(state.Deploys) != 1 {
		t.Fatalf("state %+v", state)
	}
}

func TestStopSlot_EndsTheOldVersionAtOnceAndRefusesTheServingOne(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	ctx := context.Background()
	if err := h.rt.StopSlot(ctx, testDB, "web", slotTestApp, k8s.SlotGreen); err == nil {
		t.Fatal("the slot that serves cannot be stopped")
	}
	if err := h.rt.StopSlot(ctx, testDB, "web", slotTestApp, k8s.SlotBlue); err != nil {
		t.Fatal(err)
	}
	if h.containerOf("dep-1") != nil || h.containerOf("dep-2") == nil {
		t.Fatal("the old version is gone and the new one runs")
	}
}

func TestRollingDeployEndsTheStandbyAndGoesBackToBlue(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	back := slotWorkload(t, "dep-1", k8s.SlotBlue)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, back, k8s.SlotBlue, slotNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.rollout(freeApp(), "dep-4")
	if h.containerOf("dep-2") != nil || h.containerOf("dep-1") != nil {
		t.Error("a rolling update leaves one version")
	}
	if state := h.state(); state.Live != k8s.SlotBlue || len(state.Deploys) != 1 || state.Deploys[k8s.SlotBlue] != "dep-4" {
		t.Fatalf("state %+v", state)
	}
	if stopped, _ := h.rt.RetireExpiredStandbys(context.Background(), testDB, slotNow.Add(24*time.Hour)); stopped != 0 {
		t.Errorf("no stop time outlives the standby: %d", stopped)
	}
}

func TestStandbyCopiesCountAgainstTheHostsBudget(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	before, err := h.rt.GetClusterCapacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.startSlot("dep-2", k8s.SlotGreen)
	after, err := h.rt.GetClusterCapacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	live, err := h.rt.LiveAppPods(context.Background(), testDB, slotTestApp)
	if err != nil {
		t.Fatal(err)
	}
	if after.RequestedCPUMilli != before.RequestedCPUMilli*2 || after.RequestedMemBytes != before.RequestedMemBytes*2 || live.Count != 2 {
		t.Errorf("a warm copy requests like a serving one: %+v then %+v, %d pods", before, after, live.Count)
	}
}

func TestFlipAppSlot_RefusesASlotHoldingAnotherVersionToo(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	workload := h.startSlot("dep-2", k8s.SlotGreen)
	spec, err := specFromWorkload(slotWorkload(t, "dep-3", k8s.SlotGreen))
	if err != nil {
		t.Fatal(err)
	}
	spec.Slot = "green"
	if _, err := h.rt.createAppContainer(context.Background(), spec, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, slotNow); !errors.Is(err, k8s.ErrAppRollout) {
		t.Fatalf("a slot that holds a second version is not the one asked for: %v", err)
	}
}

func TestFlipAppSlot_RefusesAWorkloadOfTheOtherSlot(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.startSlot("dep-2", k8s.SlotGreen)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, slotWorkload(t, "dep-2", k8s.SlotBlue), k8s.SlotGreen, slotNow); err == nil {
		t.Fatal("a workload rendered for blue cannot flip green")
	}
}

func TestApplyAppSlot_RefusesAnAppWithNoCopies(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	app := freeApp()
	app.Replicas = 0
	opts := renderOptions()
	opts.DeployID = "dep-2"
	inGreen, err := render(t, app, opts).IntoSlot(k8s.SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ApplyAppSlot(context.Background(), testDB, inGreen); err == nil {
		t.Fatal("a slot with no copies cannot take traffic")
	}
}

func TestSlotRecordKeepsNoStopTimeOrPendingDeployOfTheSlotThatServes(t *testing.T) {
	until := slotNow.Add(15 * time.Minute)
	h, _ := servedBlueGreen(t, until)
	record, err := h.rt.loadRecord(testProject, slotTestApp)
	if err != nil {
		t.Fatal(err)
	}
	if record.Pending != nil || record.Deploy != "dep-2" || record.Standby["blue"].Until.IsZero() {
		t.Fatalf("after the flip: %+v", record)
	}
	if err := h.rt.FlipAppSlot(context.Background(), testDB, slotWorkload(t, "dep-1", k8s.SlotBlue), k8s.SlotBlue, until); err != nil {
		t.Fatal(err)
	}
	if record, _ = h.rt.loadRecord(testProject, slotTestApp); len(record.Standby) != 1 || record.Standby["green"].Until.IsZero() {
		t.Fatalf("the slot that serves again loses its stop time: %+v", record.Standby)
	}
	h.startSlot("dep-3", k8s.SlotGreen)
	if record, _ = h.rt.loadRecord(testProject, slotTestApp); !record.Standby["green"].Until.IsZero() || record.Pending != nil && record.Pending.Deploy != "dep-3" {
		t.Fatalf("a slot written again forgets its old stop time: %+v", record)
	}
}

// aliasHolders are the deploys whose running copies the app's name on the project network resolves to.
func (h *harness) aliasHolders() []string {
	h.t.Helper()
	alias, err := h.rt.serviceAlias("web")
	if err != nil {
		h.t.Fatal(err)
	}
	var holders []string
	for _, c := range h.engine.appContainers(slotTestApp) {
		if c.state == "running" && slices.Contains(c.aliases[testNet], alias) {
			holders = append(holders, c.config.Labels[labelDeploy])
		}
	}
	return holders
}

func (h *harness) wantAliasOn(when, deployID string) {
	h.t.Helper()
	if got := h.aliasHolders(); !slices.Equal(got, []string{deployID}) {
		h.t.Fatalf("%s: the app's name resolves to %v, want only %s", when, got, deployID)
	}
}

func TestAlias_OnlyTheRoutedSlotAnswersToTheAppsName(t *testing.T) {
	until := slotNow.Add(15 * time.Minute)
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	workload := h.startSlot("dep-2", k8s.SlotGreen)
	h.wantAliasOn("while dep-2 starts beside dep-1", "dep-1")
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	h.rt.aliasWork.Wait()
	h.wantAliasOn("after the deploy", "dep-2")
	if err := h.rt.FlipAppSlot(context.Background(), testDB, slotWorkload(t, "dep-1", k8s.SlotBlue), k8s.SlotBlue, until); err != nil {
		t.Fatal(err)
	}
	h.rt.aliasWork.Wait()
	h.wantAliasOn("after the switch back", "dep-1")
}

func TestAlias_ASweepAfterARestartPutsItOnTheRoutedSlotOnly(t *testing.T) {
	until := time.Now().Add(48 * time.Hour)
	h, _ := servedBlueGreen(t, until)
	h.rt.aliasWork.Wait() // the deploy's own move takes the lock, setAlias below does not
	alias, _ := h.rt.serviceAlias("web")
	// A restart between the route write and the alias moves: the old copy still answers to the name, the new does not.
	for deployID, want := range map[string]bool{"dep-1": true, "dep-2": false} {
		if err := h.rt.setAlias(context.Background(), testProject, h.containerOf(deployID).id, alias, want); err != nil {
			t.Fatal(err)
		}
	}
	restarted, err := New(h.engine, testOptions(h.dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.RetireExpiredStandbys(context.Background(), testDB, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.wantAliasOn("after the sweep", "dep-2")
	if h.containerOf("dep-1") == nil {
		t.Fatal("the sweep inside the window keeps the warm copy")
	}
}

func limitedSlotWorkload(t *testing.T, deployID string, slot k8s.AppSlot) *k8s.AppWorkload {
	t.Helper()
	opts := limitedOptions(config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	opts.DeployID = deployID
	inSlot, err := render(t, freeApp(), opts).IntoSlot(slot)
	if err != nil {
		t.Fatal(err)
	}
	return inSlot
}

func limitersMade(h *harness) int {
	n := 0
	for _, c := range h.engine.created {
		if c.config.Labels[labelComponent] == componentEgressLimiter {
			n++
		}
	}
	return n
}

// Moving the alias takes a container off its network and back, which drops the interface the cap is set on.
func TestAlias_TheEgressCapIsSetAgainAfterTheAliasMoves(t *testing.T) {
	h := newHarness(t, withLimiter)
	ctx := context.Background()
	opts := limitedOptions(config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	opts.DeployID = "dep-1"
	first, err := render(t, freeApp(), opts).IntoSlot(k8s.SlotBlue)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ApplyAppWorkload(ctx, testDB, first); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.WaitForAppRollout(ctx, testDB, first.Deployment.Name, "dep-1", time.Second); err != nil {
		t.Fatal(err)
	}
	green := limitedSlotWorkload(t, "dep-2", k8s.SlotGreen)
	if err := h.rt.ApplyAppSlot(ctx, testDB, green); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.WaitForAppRollout(ctx, testDB, green.Deployment.Name, "dep-2", time.Second); err != nil {
		t.Fatal(err)
	}
	before := limitersMade(h)
	if err := h.rt.FlipAppSlot(ctx, testDB, green, k8s.SlotGreen, slotNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.rt.aliasWork.Wait()
	if got := limitersMade(h) - before; got != 2 {
		t.Fatalf("both containers were taken off the network and put back, so both are capped again: %d limiters ran", got)
	}
}

func TestAlias_ACopyThatCannotBeCappedAgainIsStopped(t *testing.T) {
	h := newHarness(t, withLimiter)
	ctx := context.Background()
	opts := limitedOptions(config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	opts.DeployID = "dep-1"
	if err := h.rt.ApplyAppWorkload(ctx, testDB, render(t, freeApp(), opts)); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.WaitForAppRollout(ctx, testDB, k8s.AppObjectName("web"), "dep-1", time.Second); err != nil {
		t.Fatal(err)
	}
	alias, _ := h.rt.serviceAlias("web")
	h.engine.toolOutput = func([]string) (string, int) { return "RTNETLINK answers: Operation not permitted", 2 }
	if err := h.rt.setAlias(ctx, testProject, h.containerOf("dep-1").id, alias, false); err == nil {
		t.Fatal("a cap that did not take hold is an error")
	}
	if h.containerOf("dep-1").state == "running" {
		t.Fatal("a copy that lost its cap must not keep serving")
	}
}

func TestAlias_TheNameStaysWhereTheEdgeRoutesWhileOldConnectionsDrain(t *testing.T) {
	until := time.Now().Add(48 * time.Hour)
	h := newHarness(t, func(o *Options) { o.AliasDrain = time.Hour })
	h.rollout(freeApp(), "dep-1")
	workload := h.startSlot("dep-2", k8s.SlotGreen)
	if err := h.rt.FlipAppSlot(context.Background(), testDB, workload, k8s.SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	if got := h.aliasHolders(); !slices.Equal(got, []string{"dep-1", "dep-2"}) {
		t.Fatalf("until the drain ends the old copy still answers, so its open connections are not cut: %v", got)
	}
	if _, err := h.rt.RetireExpiredStandbys(context.Background(), testDB, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := h.aliasHolders(); !slices.Equal(got, []string{"dep-1", "dep-2"}) {
		t.Fatalf("a sweep inside the drain does not cut them either: %v", got)
	}
	if _, err := h.rt.RetireExpiredStandbys(context.Background(), testDB, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.wantAliasOn("after the drain", "dep-2")
}

func TestAlias_ARemadeNetworkGivesTheNameToTheRoutedCopiesOnly(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	h.rt.aliasWork.Wait()
	apps, err := h.rt.projectApps(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	lives, err := h.rt.liveSlots(testProject)
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		settings := appEndpoints([]container.Summary{app}, lives)[app.ID]
		routed := app.Labels[labelDeploy] == "dep-2"
		if routed != (settings != nil && len(settings.Aliases) == 1) {
			t.Errorf("deploy %s: rejoins with %+v, routed %v", app.Labels[labelDeploy], settings, routed)
		}
	}
}

// The record and the route are two files: a crash between them leaves the edge on the old copies.
func TestRewriteRoutesRepairsARouteThatDoesNotMatchItsRecord(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	routePath := filepath.Join(h.dir, testProject+"."+slotTestApp+".caddy")
	stale := strings.ReplaceAll(h.route(), h.containerOf("dep-2").name, h.containerOf("dep-1").name)
	if err := os.WriteFile(routePath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if h.routedTo("dep-2") {
		t.Fatal("setup: the route should be stale")
	}
	restarted, err := New(h.engine, testOptions(h.dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.RewriteRoutes(); err != nil {
		t.Fatal(err)
	}
	if !h.routedTo("dep-2") || h.routedTo("dep-1") {
		t.Fatalf("the route follows the record again:\n%s", h.route())
	}
}

func TestAliasDrainDefaultsToTheAppsStopTime(t *testing.T) {
	opts := testOptions(t.TempDir())
	opts.AliasDrain = 0
	rt, err := New(newFakeEngine(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if rt.opts.AliasDrain != 30*time.Second {
		t.Fatalf("drain %s, want the 30 s an app is given to stop", rt.opts.AliasDrain)
	}
}

func deployLimitedAndVerify(t *testing.T, h *harness) {
	t.Helper()
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	verified(t, h)
}

// A remade project network takes every app off and puts it back: the interface the cap was set on is new.
func TestARemadeNetworkCapsTheAppsAgain(t *testing.T) {
	h := newHarness(t, withLimiter)
	deployLimitedAndVerify(t, h)
	before := limitersMade(h)
	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if option, _ := projectNetworkOption(h); option != gatewayIsolated {
		t.Fatalf("setup: the network was not remade: %+v", h.engine.networks[testNet].options)
	}
	if got := limitersMade(h) - before; got != 1 {
		t.Fatalf("the app that rejoined is capped again: %d limiters ran", got)
	}
}

func TestARemadeNetworkStopsAnAppThatCannotBeCappedAgain(t *testing.T) {
	h := newHarness(t, withLimiter)
	deployLimitedAndVerify(t, h)
	h.engine.toolOutput = func([]string) (string, int) { return "RTNETLINK answers: Operation not permitted", 2 }
	if err := h.rt.Reconcile(context.Background()); err == nil {
		t.Fatal("an app that lost its cap is an error")
	}
	if h.containerOf("dep-1").state == "running" {
		t.Fatal("an app that lost its cap must not keep serving")
	}
}

func TestRewriteRoutesSkipsABadRecordAndWritesTheGoodOnes(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	routePath := filepath.Join(h.dir, testProject+"."+slotTestApp+".caddy")
	if err := os.WriteFile(routePath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, testProject+".bad-app.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(h.engine, testOptions(h.dir))
	if err != nil {
		t.Fatal(err)
	}
	var warned []string
	restarted.warn = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	if err := restarted.RewriteRoutes(); err != nil {
		t.Fatalf("one bad record must not stop the platform: %v", err)
	}
	if !h.routedTo("dep-2") {
		t.Fatalf("the good record was not written:\n%s", h.route())
	}
	if len(warned) == 0 || !strings.Contains(strings.Join(warned, "\n"), "bad-app") || strings.Contains(strings.Join(warned, "\n"), slotTestApp) {
		t.Fatalf("the bad record is logged by name: %v", warned)
	}
}

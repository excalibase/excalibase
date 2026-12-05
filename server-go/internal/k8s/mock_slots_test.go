package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	mockNS      = "ns1"
	mockApp     = "shop"
	mockDeploy1 = "deploy-1"
	mockDeploy2 = "deploy-2"
)

var errSlotInjected = errors.New("injected slot failure")

func mockSlotWorkload(appName string, slot AppSlot, deployID string, replicas int32) *AppWorkload {
	return &AppWorkload{Deployment: &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        AppSlotDeploymentName(appName, slot),
			Labels:      map[string]string{AppLabelName: appName},
			Annotations: map[string]string{appDeployAnnotation: deployID},
		},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas},
	}}
}

func mockAdopted(t *testing.T) (*MockClient, *apphost.App) {
	t.Helper()
	m := NewMockClient()
	m.AppWorkloads[mockNS+"/"+AppObjectName(mockApp)] = mockSlotWorkload(mockApp, SlotBlue, mockDeploy1, 2)
	app := &apphost.App{Name: mockApp}
	if err := m.AdoptBlueSlot(context.Background(), mockNS, app, time.Hour); err != nil {
		t.Fatal(err)
	}
	return m, app
}

func TestMockSlots_AnAdoptedWorkloadIsBlueAndLiveAndRunsItsDeploy(t *testing.T) {
	m, app := mockAdopted(t)
	if got := m.LiveSlotOf(mockNS, app.Name); got != SlotBlue {
		t.Errorf("live %q", got)
	}
	if id, ok := m.SlotDeploy(mockNS, app.Name, SlotBlue); !ok || id != mockDeploy1 {
		t.Errorf("blue runs %q, %v", id, ok)
	}
	if _, ok := m.SlotDeploy(mockNS, app.Name, SlotGreen); ok {
		t.Error("green exists before it was applied")
	}
	// adopting again keeps what is recorded
	m.SetLiveSlot(mockNS, app.Name, SlotGreen)
	m.AppWorkloads[mockNS+"/"+AppObjectName(mockApp)].Deployment.Annotations[appDeployAnnotation] = mockDeploy2
	if err := m.AdoptBlueSlot(context.Background(), mockNS, app, time.Hour); err != nil {
		t.Fatal(err)
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotGreen {
		t.Error("a second adopt moved the live slot")
	}
	if id, _ := m.SlotDeploy(mockNS, app.Name, SlotBlue); id != mockDeploy1 {
		t.Errorf("a second adopt rewrote blue's deploy to %q", id)
	}
}

func TestMockSlots_AdoptWithoutAWorkloadRecordsBlueLiveOnly(t *testing.T) {
	m := NewMockClient()
	app := &apphost.App{Name: mockApp}
	if err := m.AdoptBlueSlot(context.Background(), mockNS, app, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.SlotDeploy(mockNS, app.Name, SlotBlue); ok {
		t.Error("a slot appeared from nothing")
	}
	state, err := m.AppSlotState(context.Background(), mockNS, app)
	if err != nil || state.Live != SlotBlue || len(state.Deploys) != 0 {
		t.Errorf("state %+v, %v", state, err)
	}
}

func TestMockSlots_StateReadsTrackedSlotsAndFallsBackToTheBlueWorkload(t *testing.T) {
	m := NewMockClient()
	app := &apphost.App{Name: mockApp}
	m.AppWorkloads[mockNS+"/"+AppObjectName(mockApp)] = mockSlotWorkload(mockApp, SlotBlue, mockDeploy1, 1)
	state, err := m.AppSlotState(context.Background(), mockNS, app)
	if err != nil || state.Deploys[SlotBlue] != mockDeploy1 {
		t.Fatalf("untracked blue is read from its workload: %+v, %v", state, err)
	}
	m.SeedSlotDeploy(mockNS, app.Name, SlotBlue, mockDeploy2)
	m.SeedSlotDeploy(mockNS, app.Name, SlotGreen, "deploy-3")
	state, err = m.AppSlotState(context.Background(), mockNS, app)
	if err != nil || state.Deploys[SlotBlue] != mockDeploy2 || state.Deploys[SlotGreen] != "deploy-3" {
		t.Errorf("tracked slots: %+v, %v", state, err)
	}
	state.Deploys[SlotBlue] = "mutated"
	if id, _ := m.SlotDeploy(mockNS, app.Name, SlotBlue); id != mockDeploy2 {
		t.Error("the returned state aliases the mock's own map")
	}
}

func TestMockSlots_ApplyRecordsTheSlotsDeployAndClearsItsStoppedMark(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	green := mockSlotWorkload(app.Name, SlotGreen, mockDeploy2, 2)
	if err := m.ApplyAppSlot(ctx, mockNS, green); err != nil {
		t.Fatal(err)
	}
	if id, ok := m.SlotDeploy(mockNS, app.Name, SlotGreen); !ok || id != mockDeploy2 {
		t.Errorf("green runs %q, %v", id, ok)
	}
	if id, _ := m.SlotDeploy(mockNS, app.Name, SlotBlue); id != mockDeploy1 {
		t.Errorf("applying green changed blue to %q", id)
	}
	if m.AppWorkloads[mockNS+"/"+green.Deployment.Name] != green {
		t.Error("the workload was not stored under the slot's Deployment name")
	}
	if err := m.StopSlot(ctx, mockNS, app.Name, "", SlotGreen); err != nil {
		t.Fatal(err)
	}
	if !m.SlotStopped(mockNS, app.Name, SlotGreen) {
		t.Fatal("setup: green not stopped")
	}
	if err := m.ApplyAppSlot(ctx, mockNS, green); err != nil {
		t.Fatal(err)
	}
	if m.SlotStopped(mockNS, app.Name, SlotGreen) {
		t.Error("a slot given a new version is still marked stopped")
	}
	blue := mockSlotWorkload(app.Name, SlotBlue, "deploy-4", 2)
	if err := m.ApplyAppSlot(ctx, mockNS, blue); err != nil {
		t.Fatal(err)
	}
	if id, _ := m.SlotDeploy(mockNS, app.Name, SlotBlue); id != "deploy-4" {
		t.Errorf("blue runs %q", id)
	}
}

func TestMockSlots_FlipMovesTrafficAndMarksTheOldSlotStandby(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	green := mockSlotWorkload(app.Name, SlotGreen, mockDeploy2, 2)
	until := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if err := m.FlipAppSlot(ctx, mockNS, green, SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotGreen {
		t.Error("traffic did not move")
	}
	if got := m.StandbyUntil(mockNS, app.Name, SlotBlue); !got.Equal(until) {
		t.Errorf("blue standby %v, want %v", got, until)
	}
	if err := m.FlipAppSlot(ctx, mockNS, mockSlotWorkload(app.Name, SlotBlue, mockDeploy1, 2), SlotBlue, until.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotBlue).IsZero() {
		t.Error("the slot that serves again kept its stop time")
	}
	if got := m.StandbyUntil(mockNS, app.Name, SlotGreen); !got.Equal(until.Add(time.Hour)) {
		t.Errorf("green standby %v", got)
	}
}

func TestMockSlots_FlipRefusesATargetWithNoCopies(t *testing.T) {
	m, app := mockAdopted(t)
	err := m.FlipAppSlot(context.Background(), mockNS, mockSlotWorkload(app.Name, SlotGreen, mockDeploy2, 0), SlotGreen, time.Now())
	if err == nil {
		t.Fatal("traffic moved to a slot with no ready copies")
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotBlue {
		t.Error("a refused flip moved traffic")
	}
}

var mockFlipUntil = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func mockFlipGreen(m *MockClient, app *apphost.App) error {
	return m.FlipAppSlot(context.Background(), mockNS, mockSlotWorkload(app.Name, SlotGreen, mockDeploy2, 2), SlotGreen, mockFlipUntil)
}

func TestMockSlots_AFlipThatFailsBeforeAnythingMovesLeavesBlueServing(t *testing.T) {
	m, app := mockAdopted(t)
	m.SetSlotError("flip", errSlotInjected)
	if err := mockFlipGreen(m, app); !errors.Is(err, errSlotInjected) {
		t.Errorf("err %v", err)
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotBlue {
		t.Error("traffic moved")
	}
}

func TestMockSlots_AFlipThatMovedTrafficButNotTheStopTimeSaysSo(t *testing.T) {
	m, app := mockAdopted(t)
	m.SetSlotError("flip-after-move", errSlotInjected)
	if err := mockFlipGreen(m, app); !errors.Is(err, errSlotInjected) {
		t.Errorf("err %v", err)
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotGreen {
		t.Error("traffic did not move")
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotBlue).IsZero() {
		t.Error("the stop time was written despite the injected failure")
	}
}

func TestMockSlots_AFlipWhoseRouteIsNotWrittenKeepsTheStopTime(t *testing.T) {
	m, app := mockAdopted(t)
	m.SetSlotError("flip-route", errSlotInjected)
	if err := mockFlipGreen(m, app); !errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Errorf("err %v", err)
	}
	if m.LiveSlotOf(mockNS, app.Name) != SlotGreen {
		t.Error("traffic did not move")
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotBlue).Equal(mockFlipUntil) {
		t.Error("the old slot lost its stop time")
	}
}

func TestMockSlots_ARouteThatFailsOnceFailsTheRetryEarlierWhenToldTo(t *testing.T) {
	m, app := mockAdopted(t)
	m.SetSlotError("flip-route-once", errSlotInjected)
	m.SetSlotError("flip-then", errors.New("retry refused"))
	if err := mockFlipGreen(m, app); !errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Fatalf("first flip: %v", err)
	}
	if err := mockFlipGreen(m, app); err == nil || errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Errorf("the retry must fail with the injected error, got %v", err)
	}
}

func TestMockSlots_ARouteThatFailsOnceLetsTheRetryPass(t *testing.T) {
	m, app := mockAdopted(t)
	m.SetSlotError("flip-route-once", errSlotInjected)
	if err := mockFlipGreen(m, app); !errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Fatalf("first flip: %v", err)
	}
	if err := mockFlipGreen(m, app); err != nil {
		t.Errorf("the second flip must pass, got %v", err)
	}
}

func TestMockSlots_StopAndMarkRefuseTheSlotThatServes(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	if err := m.StopSlot(ctx, mockNS, app.Name, "", SlotBlue); err == nil {
		t.Error("the slot that serves was stopped")
	}
	if err := m.MarkStandby(ctx, mockNS, app.Name, "", SlotBlue, time.Now()); err == nil {
		t.Error("the slot that serves was given a stop time")
	}
	if m.SlotStopped(mockNS, app.Name, SlotBlue) || !m.StandbyUntil(mockNS, app.Name, SlotBlue).IsZero() {
		t.Error("a refused call left a mark behind")
	}
	until := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if err := m.MarkStandby(ctx, mockNS, app.Name, "", SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotGreen).Equal(until) {
		t.Error("the stop time was not recorded")
	}
	if err := m.StopSlot(ctx, mockNS, app.Name, "", SlotGreen); err != nil {
		t.Fatal(err)
	}
	if !m.SlotStopped(mockNS, app.Name, SlotGreen) || !m.StandbyUntil(mockNS, app.Name, SlotGreen).IsZero() {
		t.Error("a stop must mark the slot stopped and drop its time")
	}
}

func TestMockSlots_DiscardRemovesTheSlotItsTimeAndItsWorkload(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	green := mockSlotWorkload(app.Name, SlotGreen, mockDeploy2, 2)
	if err := m.ApplyAppSlot(ctx, mockNS, green); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkStandby(ctx, mockNS, app.Name, "", SlotGreen, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.DiscardAppSlot(ctx, mockNS, app.Name, "", SlotGreen); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.SlotDeploy(mockNS, app.Name, SlotGreen); ok {
		t.Error("the slot still has a deploy")
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotGreen).IsZero() {
		t.Error("the slot kept its time")
	}
	if _, ok := m.AppWorkloads[mockNS+"/"+green.Deployment.Name]; ok {
		t.Error("the workload was not deleted")
	}
	if id, ok := m.SlotDeploy(mockNS, app.Name, SlotBlue); !ok || id != mockDeploy1 {
		t.Errorf("discarding green touched blue: %q, %v", id, ok)
	}
}

func TestMockSlots_RetireStopsOnlyExpiredSlotsInTheNamespaceAndNeverTheOneThatServes(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if err := m.MarkStandby(ctx, mockNS, app.Name, "", SlotGreen, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkStandby(ctx, mockNS, "other", "", SlotGreen, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkStandby(ctx, "ns2", "elsewhere", "", SlotGreen, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkStandby(ctx, mockNS, "later", "", SlotGreen, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	m.SetLiveSlot(mockNS, "other", SlotGreen) // marked, but it serves: untouched
	n, err := m.RetireExpiredStandbys(ctx, mockNS, now)
	if err != nil || n != 1 {
		t.Fatalf("retired %d, %v; want 1", n, err)
	}
	if !m.SlotStopped(mockNS, app.Name, SlotGreen) {
		t.Error("the expired slot kept running")
	}
	if m.SlotStopped(mockNS, "other", SlotGreen) {
		t.Error("the slot that serves was stopped")
	}
	if m.SlotStopped("ns2", "elsewhere", SlotGreen) {
		t.Error("another namespace was swept")
	}
	if m.SlotStopped(mockNS, "later", SlotGreen) {
		t.Error("a slot whose time has not come was stopped")
	}
}

func TestMockSlots_StampGivesAnUnmarkedRunningStandbyATime(t *testing.T) {
	m, app := mockAdopted(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	m.SeedSlotDeploy(mockNS, app.Name, SlotGreen, mockDeploy2)
	m.SeedSlotDeploy(mockNS, "stopped-app", SlotBlue, mockDeploy2)
	m.SetLiveSlot(mockNS, "stopped-app", SlotGreen)
	m.SeedSlotDeploy(mockNS, "stopped-app", SlotGreen, mockDeploy2)
	if err := m.StopSlot(ctx, mockNS, "stopped-app", "", SlotBlue); err != nil {
		t.Fatal(err)
	}
	m.SeedSlotDeploy("ns2", "elsewhere", SlotGreen, mockDeploy2)
	n, err := m.StampUnmarkedStandbys(ctx, mockNS, now, 15*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("stamped %d, %v; want 1", n, err)
	}
	if got := m.StandbyUntil(mockNS, app.Name, SlotGreen); !got.Equal(now.Add(15 * time.Minute)) {
		t.Errorf("green stamped %v", got)
	}
	if !m.StandbyUntil(mockNS, app.Name, SlotBlue).IsZero() {
		t.Error("the slot that serves was stamped")
	}
	if !m.StandbyUntil(mockNS, "stopped-app", SlotBlue).IsZero() {
		t.Error("a stopped slot was stamped")
	}
	if !m.StandbyUntil("ns2", "elsewhere", SlotGreen).IsZero() {
		t.Error("another namespace was stamped")
	}
	if n, _ := m.StampUnmarkedStandbys(ctx, mockNS, now, time.Hour); n != 0 {
		t.Errorf("a slot with a time was stamped again: %d", n)
	}
	m.UnmarkStandby(mockNS, app.Name, SlotGreen)
	if n, _ := m.StampUnmarkedStandbys(ctx, mockNS, now, time.Hour); n != 1 {
		t.Errorf("after UnmarkStandby the slot must be stampable again, stamped %d", n)
	}
}

func TestMockSlots_EveryOperationFailsWithItsInjectedErrorAndIsRecorded(t *testing.T) {
	ctx := context.Background()
	app := &apphost.App{Name: mockApp}
	workload := mockSlotWorkload(mockApp, SlotGreen, mockDeploy2, 2)
	ops := map[string]func(m *MockClient) error{
		"state":   func(m *MockClient) error { _, err := m.AppSlotState(ctx, mockNS, app); return err },
		"adopt":   func(m *MockClient) error { return m.AdoptBlueSlot(ctx, mockNS, app, time.Hour) },
		"apply":   func(m *MockClient) error { return m.ApplyAppSlot(ctx, mockNS, workload) },
		"flip":    func(m *MockClient) error { return m.FlipAppSlot(ctx, mockNS, workload, SlotGreen, time.Now()) },
		"stop":    func(m *MockClient) error { return m.StopSlot(ctx, mockNS, mockApp, "", SlotGreen) },
		"discard": func(m *MockClient) error { return m.DiscardAppSlot(ctx, mockNS, mockApp, "", SlotGreen) },
		"retire":  func(m *MockClient) error { _, err := m.RetireExpiredStandbys(ctx, mockNS, time.Now()); return err },
		"mark":    func(m *MockClient) error { return m.MarkStandby(ctx, mockNS, mockApp, "", SlotGreen, time.Now()) },
		"stamp": func(m *MockClient) error {
			_, err := m.StampUnmarkedStandbys(ctx, mockNS, time.Now(), time.Minute)
			return err
		},
	}
	for op, call := range ops {
		m := NewMockClient()
		m.SetSlotError(op, errSlotInjected)
		if err := call(m); !errors.Is(err, errSlotInjected) {
			t.Errorf("%s: err %v", op, err)
		}
		if len(m.Calls) == 0 || m.Calls[len(m.Calls)-1] != "Slot:"+op {
			t.Errorf("%s: calls %v", op, m.Calls)
		}
		m.SetSlotError(op, nil)
		if err := call(m); err != nil {
			t.Errorf("%s: clearing the error must let the call pass, got %v", op, err)
		}
	}
}

func TestMockSlots_AnAppWithNoRecordIsBlueUntilTheTestSetsItLive(t *testing.T) {
	m := NewMockClient()
	if got := m.LiveSlotOf(mockNS, mockApp); got != SlotBlue {
		t.Fatalf("live %q before anything is recorded", got)
	}
	m.SetLiveSlot(mockNS, mockApp, SlotGreen)
	if got := m.LiveSlotOf(mockNS, mockApp); got != SlotGreen {
		t.Errorf("live %q after SetLiveSlot", got)
	}
	if got := m.LiveSlotOf(mockNS, "other"); got != SlotBlue {
		t.Errorf("another app reads %q", got)
	}
}

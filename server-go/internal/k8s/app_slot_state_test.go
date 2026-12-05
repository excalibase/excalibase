package k8s

import (
	"context"
	"testing"
	"time"
)

func TestAppSlotState_NothingDeployedIsBlueWithNoSlots(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	state, err := c.AppSlotState(context.Background(), testNamespace, fullApp())
	if err != nil {
		t.Fatal(err)
	}
	if state.Live != SlotBlue || len(state.Deploys) != 0 {
		t.Fatalf("%+v", state)
	}
}

func TestAppSlotState_ReadsTheLiveSlotAndEachSlotsDeploy(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	state, err := c.AppSlotState(context.Background(), testNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	blueDeploy := readSlotDeployment(t, c, app, SlotBlue).Annotations[appDeployAnnotation]
	if state.Live != SlotBlue || state.Deploys[SlotBlue] != blueDeploy || blueDeploy == "" {
		t.Fatalf("%+v (blue deploy %q)", state, blueDeploy)
	}
	workload := mustRender(t, app, newResolver())
	green, err := workload.IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	green.Deployment.Annotations = map[string]string{appDeployAnnotation: "dep-green"}
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	state, err = c.AppSlotState(context.Background(), testNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	if state.Live != SlotGreen || state.Deploys[SlotGreen] != "dep-green" || state.Deploys[SlotBlue] != blueDeploy {
		t.Fatalf("%+v", state)
	}
}

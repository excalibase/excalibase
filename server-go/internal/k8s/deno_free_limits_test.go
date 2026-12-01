package k8s

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func denoPodAnnotations(t *testing.T, c *Client) map[string]string {
	t.Helper()
	dep, err := c.clientset.AppsV1().Deployments(egressNS).Get(context.Background(), denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return dep.Spec.Template.Annotations
}

func TestANewFunctionRuntimeOfALimitedPlanIsCapped(t *testing.T) {
	c := newFakeClient()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", EgressBitsPerSecond: 1_000_000}
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if got := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; got != "1000000" {
		t.Errorf("annotation %q", got)
	}
}

func TestAFunctionRuntimeWithNoCapCarriesNoAnnotation(t *testing.T) {
	c := newFakeClient()
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; ok {
		t.Error("no cap, no annotation")
	}
}

// A live runtime is never rolled just to cap it: it takes the cap when it is
// next updated for another reason, or recreated.
func TestALiveFunctionRuntimeIsNotRolledToApplyACap(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	uncapped := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}
	if err := c.EnsureDenoRuntime(ctx, egressNS, uncapped); err != nil {
		t.Fatal(err)
	}
	capped := uncapped
	capped.EgressBitsPerSecond = 1_000_000
	if err := c.EnsureDenoRuntime(ctx, egressNS, capped); err != nil {
		t.Fatal(err)
	}
	if _, ok := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; ok {
		t.Error("an unchanged runtime must not be touched by a plan's cap")
	}
}

func TestAFunctionRuntimeUpdatedForAnotherReasonTakesTheCap(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", AllowedHosts: []string{"api.example.com"}}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	spec.AllowedHosts = []string{"api.example.com", "cdn.example.com"}
	spec.EgressBitsPerSecond = 1_000_000
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if got := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; got != "1000000" {
		t.Errorf("annotation %q", got)
	}
}

func TestALiveFunctionRuntimeTakesAPlanCapInPlace(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	changed, err := c.ApplyFunctionRuntimeCap(ctx, egressNS, 1_000_000)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if got := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; got != "1000000" {
		t.Errorf("annotation %q", got)
	}
}

func TestAFunctionRuntimeAlreadyAtItsCapIsLeftAlone(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", EgressBitsPerSecond: 1_000_000}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	changed, err := c.ApplyFunctionRuntimeCap(ctx, egressNS, 1_000_000)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
}

func TestAFunctionRuntimeLosesItsCapWhenThePlanHasNone(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", EgressBitsPerSecond: 1_000_000}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	changed, err := c.ApplyFunctionRuntimeCap(ctx, egressNS, 0)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if _, ok := denoPodAnnotations(t, c)[egressBandwidthAnnotation]; ok {
		t.Error("the cap should be gone")
	}
}

func TestAProjectWithoutAFunctionRuntimeIsNotCreatedOne(t *testing.T) {
	c := newFakeClient()
	changed, err := c.ApplyFunctionRuntimeCap(context.Background(), egressNS, 1_000_000)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Get(context.Background(), denoRuntimeName, metav1.GetOptions{}); err == nil {
		t.Error("a runtime must not be created to cap it")
	}
}

package k8s

import (
	"context"
	"errors"
	"maps"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// halfStarted is a cluster where the first start was cut off by cause once the runtime's Deployment was made.
func halfStarted(t *testing.T, cause error) *Client {
	t.Helper()
	c := newFakeClient()
	gone := true
	c.clientset.(*fake.Clientset).PrependReactor("create", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		if gone {
			gone = false
			return true, nil, cause
		}
		return false, nil, nil
	})
	err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"})
	if !errors.Is(err, cause) {
		t.Fatalf("the first start: %v", err)
	}
	denoDeployment(t, c)
	return c
}

var errCutOff = errors.New("the server went away")

// reachesItsPods fails unless the runtime's Service exists and selects the pods its Deployment makes.
func reachesItsPods(t *testing.T, c *Client) {
	t.Helper()
	svc, err := c.clientset.CoreV1().Services(egressNS).Get(context.Background(), denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the runtime has no address: %v", err)
	}
	if pods := denoDeployment(t, c).Spec.Template.Labels; !maps.Equal(svc.Spec.Selector, pods) {
		t.Errorf("the address selects %v, the pods are %v", svc.Spec.Selector, pods)
	}
}

// EXC-1543: a start cut off between the Deployment and its Service is completed by the next call, whoever makes it.
func TestEnsureDenoRuntime_CompletesAStartThatWasCutOff(t *testing.T) {
	ctx := context.Background()
	for name, spec := range map[string]DenoRuntimeSpec{
		"the same call again":         {Image: egressImage, RuntimeSecret: "s", Tier: "FREE"},
		"another list of hosts":       {Image: egressImage, RuntimeSecret: "s", Tier: "FREE", AllowedHosts: []string{"a.example.com"}},
		"the plan changed in between": {Image: egressImage, RuntimeSecret: "s", Tier: "STANDARD"},
	} {
		t.Run(name, func(t *testing.T) {
			c := halfStarted(t, errCutOff)
			for range 2 {
				if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
					t.Fatal(err)
				}
				reachesItsPods(t, c)
			}
			// The cut-off try and the one that completed it: a runtime that is whole is not written to again.
			if tries := countActions(c, "create", "services"); tries != 2 {
				t.Errorf("%d tries to make the address, want 2", tries)
			}
		})
	}
}

func TestEnsureDenoRuntime_CompletesACutOffStartThatWasStoppedSince(t *testing.T) {
	ctx := context.Background()
	c := halfStarted(t, errCutOff)
	if err := c.WithdrawProjectWorkloads(ctx, egressNS, WithdrawOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); err != nil {
		t.Fatal(err)
	}
	reachesItsPods(t, c)
}

// A cluster that cannot say whether the address exists fails the call: it is not taken for whole.
func TestEnsureDenoRuntime_SaysWhenTheAddressCannotBeRead(t *testing.T) {
	c := halfStarted(t, errCutOff)
	away := errors.New("the cluster does not answer")
	c.clientset.(*fake.Clientset).PrependReactor("get", "services", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, away })
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); !errors.Is(err, away) {
		t.Fatalf("err = %v", err)
	}
}

// The caller that was cut off is told so, and not that the runtime is there.
func TestEnsureDenoRuntime_ACancelledStartIsNotASuccess(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) { halfStarted(t, cause) })
	}
}

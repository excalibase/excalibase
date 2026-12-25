package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

// EXC-1290: two callers, or two replicas, bring one runtime to its spec at the same moment. The one whose write
// comes second reads again and retries; its caller is not told the runtime is unavailable.
func TestEnsureDenoRuntimeRetriesAWriteAnotherCallerGotInBefore(t *testing.T) {
	before := DenoRuntimeSpec{Image: oldRuntime, RuntimeSecret: "old"}
	after := DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "new", AllowedHosts: []string{"a.example.com"}}
	for _, resource := range []string{"deployments", "networkpolicies", "secrets"} {
		t.Run(resource, func(t *testing.T) {
			c := newFakeClient()
			ctx := context.Background()
			if err := c.EnsureDenoRuntime(ctx, egressNS, before); err != nil {
				t.Fatal(err)
			}
			refusals := refuseOnce(c, "update", resource, func(name string) error {
				return apierrors.NewConflict(schema.GroupResource{Resource: resource}, name, nil)
			})
			if err := c.EnsureDenoRuntime(ctx, egressNS, after); err != nil {
				t.Fatalf("after a conflict: %v", err)
			}
			if *refusals != 1 {
				t.Fatalf("%d conflicts met, want 1", *refusals)
			}
			dep, err := c.clientset.AppsV1().Deployments(egressNS).Get(ctx, denoRuntimeName, metav1.GetOptions{})
			if err != nil || dep.Spec.Template.Spec.Containers[0].Image != newRuntime {
				t.Fatalf("runtime not brought to its spec: %v", err)
			}
		})
	}
}

// Two callers that both find nothing: the second one's create is refused, and it carries on with what is there.
func TestEnsureDenoRuntimeRetriesACreateAnotherCallerMadeFirst(t *testing.T) {
	for _, resource := range []string{"networkpolicies", "secrets"} {
		t.Run(resource, func(t *testing.T) {
			c := newFakeClient()
			refusals := refuseOnce(c, "create", resource, func(name string) error {
				return apierrors.NewAlreadyExists(schema.GroupResource{Resource: resource}, name)
			})
			spec := DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "s"}
			if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
				t.Fatalf("after another caller's create: %v", err)
			}
			if *refusals != 1 {
				t.Fatalf("%d refusals met, want 1", *refusals)
			}
		})
	}
}

// refuseOnce makes the API refuse the next such write, as it does when another writer got there first.
func refuseOnce(c *Client, verb, resource string, refusal func(name string) error) *int {
	met := 0
	c.clientset.(*fake.Clientset).PrependReactor(verb, resource, func(clienttesting.Action) (bool, runtime.Object, error) {
		if met > 0 {
			return false, nil, nil
		}
		met++
		return true, nil, refusal(denoRuntimeName)
	})
	return &met
}

// A deletion or suspension that stops the runtime while it is being brought to its spec wins: the retry finds it
// newly stopped and leaves it so, both for a call that began on a running one and for one that had just
// restarted a stopped one.
func TestARuntimeStoppedDuringEnsureStaysStopped(t *testing.T) {
	for name, stoppedBefore := range map[string]bool{"running": false, "restarted by this call": true} {
		t.Run(name, func(t *testing.T) {
			c := newFakeClient()
			ctx := context.Background()
			if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: oldRuntime, RuntimeSecret: "s"}); err != nil {
				t.Fatal(err)
			}
			if stoppedBefore {
				changeRuntime(t, c, pauseDeployment)
			}
			done := stopBeforeTheNewImageIsWritten(t, c)
			err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "s"})
			if !*done || err == nil || apierrors.IsConflict(err) {
				t.Fatalf("stop met %v, error %v", *done, err)
			}
			if got := *readRuntime(t, c).Spec.Replicas; got != 0 {
				t.Fatalf("stopped runtime started again: %d replicas", got)
			}
		})
	}
}

// stopBeforeTheNewImageIsWritten stops the runtime just ahead of the write that brings it to the new image,
// which the API then refuses; it answers whether that happened.
func stopBeforeTheNewImageIsWritten(t *testing.T, c *Client) *bool {
	met := false
	c.clientset.(*fake.Clientset).PrependReactor("update", "deployments",
		func(action clienttesting.Action) (bool, runtime.Object, error) {
			written := action.(clienttesting.UpdateAction).GetObject().(*appsv1.Deployment)
			if met || written.Spec.Template.Spec.Containers[0].Image != newRuntime {
				return false, nil, nil
			}
			met = true
			changeRuntime(t, c, pauseDeployment)
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "deployments"}, denoRuntimeName, nil)
		})
	return &met
}

// The call that found the runtime stopped still starts it when its write afterwards has to be retried.
func TestAStoppedRuntimeIsStartedThroughAConflict(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: oldRuntime, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	changeRuntime(t, c, pauseDeployment)
	refusals := refuseOnce(c, "update", "secrets", func(name string) error {
		return apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, name, nil)
	})
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "new"}); err != nil {
		t.Fatal(err)
	}
	dep := readRuntime(t, c)
	if *refusals != 1 || *dep.Spec.Replicas != 1 || dep.Spec.Template.Spec.Containers[0].Image != newRuntime {
		t.Fatalf("conflicts %d, replicas %d", *refusals, *dep.Spec.Replicas)
	}
}

// A retry writes what is wanted now, not what was wanted when the call began: a host removed meanwhile stays out.
func TestARetriedEnsureBuildsItsSpecAgain(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: oldRuntime, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	refuseOnce(c, "update", "deployments", func(name string) error {
		return apierrors.NewConflict(schema.GroupResource{Resource: "deployments"}, name, nil)
	})
	now := DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "s"}
	stale := now
	stale.AllowedHosts = []string{"removed.example.com"}
	stale.Refresh = func() DenoRuntimeSpec { return now }
	if err := c.EnsureDenoRuntime(ctx, egressNS, stale); err != nil {
		t.Fatal(err)
	}
	if got := currentAllowedHosts(readRuntime(t, c)); got != workerAllowedHosts(now) {
		t.Fatalf("allowed hosts %q", got)
	}
}

func readRuntime(t *testing.T, c *Client) *appsv1.Deployment {
	t.Helper()
	dep, err := c.clientset.AppsV1().Deployments(egressNS).Get(context.Background(), denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

// changeRuntime is another writer: it writes past the reactors, straight into what the API holds.
func changeRuntime(t *testing.T, c *Client, change func(*appsv1.Deployment) error) {
	t.Helper()
	tracker := c.clientset.(*fake.Clientset).Tracker()
	gvr := appsv1.SchemeGroupVersion.WithResource("deployments")
	held, err := tracker.Get(gvr, egressNS, denoRuntimeName)
	if err != nil {
		t.Fatal(err)
	}
	dep := held.(*appsv1.Deployment).DeepCopy()
	if err := change(dep); err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(gvr, dep, egressNS); err != nil {
		t.Fatal(err)
	}
}

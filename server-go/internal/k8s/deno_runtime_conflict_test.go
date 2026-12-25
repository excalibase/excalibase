package k8s

import (
	"context"
	"testing"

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

package k8s

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// No traffic flows in these tests: they read the Service, the policy and a copy's ports, and work out
// where a visitor would end up, as the cluster does.

// portReached is the port on which the Service's HTTP port reaches a pod: a number is taken as it is, a
// name is looked up in that pod. 0 is a pod it cannot reach.
func portReached(service *corev1.Service, pod corev1.PodSpec) int32 {
	for _, port := range service.Spec.Ports {
		if port.Port != appServicePort {
			continue
		}
		if port.TargetPort.Type == intstr.Int {
			return port.TargetPort.IntVal
		}
		return namedPort(pod, port.TargetPort.StrVal)
	}
	return 0
}

func namedPort(pod corev1.PodSpec, name string) int32 {
	for _, container := range pod.Containers {
		for _, port := range container.Ports {
			if port.Name == name {
				return port.ContainerPort
			}
		}
	}
	return 0
}

// admitted says whether every rule of the app's own ingress policy, the edge's and the node's, lets
// traffic to number into the pod.
func admitted(t *testing.T, c *Client, pod corev1.PodSpec, number int32) bool {
	t.Helper()
	policy, err := c.GetCRD(context.Background(), CiliumNetworkPolicyGVR, testNamespace, AppIngressPolicyName("web"))
	if err != nil {
		t.Fatalf("read the ingress policy: %v", err)
	}
	rules := ingressPolicySpec(t, policy).Ingress
	for _, rule := range rules {
		if !slices.ContainsFunc(rule.ToPorts[0].Ports, func(port ciliumPort) bool {
			return port.Port == strconv.Itoa(int(number)) || namedPort(pod, port.Port) == number
		}) {
			return false
		}
	}
	return len(rules) > 0
}

// requireServed fails unless a visitor gets through the Service and the policy to the port the pod listens on.
func requireServed(t *testing.T, c *Client, which string, pod corev1.PodSpec, listens int32) {
	t.Helper()
	if got := portReached(appServiceNow(t, c, minimalApp()), pod); got != listens {
		t.Errorf("the service sends visitors to port %d of %s, which listens on %d", got, which, listens)
	}
	if !admitted(t, c, pod, listens) {
		t.Errorf("the ingress policy keeps visitors out of %s, which listens on %d", which, listens)
	}
}

func webOnPort(port int) *apphost.App {
	app := minimalApp()
	app.Port = port
	return app
}

func copyOf(workload *AppWorkload) corev1.PodSpec { return workload.Deployment.Spec.Template.Spec }

func mustApply(t *testing.T, c *Client, workload *AppWorkload) {
	t.Helper()
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, workload); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

// withoutPortNames is a pod as it was made before container ports had names.
func withoutPortNames(pod corev1.PodSpec) corev1.PodSpec {
	bare := *pod.DeepCopy()
	for i := range bare.Containers {
		for j := range bare.Containers[i].Ports {
			bare.Containers[i].Ports[j].Name = ""
		}
	}
	return bare
}

// A deploy to another port whose copies never get ready leaves the ones that serve reachable, and so does
// the way back.
func TestPortChange_ReachesTheOldCopiesAndTheNew(t *testing.T) {
	c := newFakeClient()
	before := mustRender(t, webOnPort(8080), newResolver())
	after := mustRender(t, webOnPort(9090), newResolver())
	for step, workload := range []*AppWorkload{before, after, before} {
		mustApply(t, c, workload)
		requireServed(t, c, "a copy of the first version", copyOf(before), 8080)
		if step > 0 {
			requireServed(t, c, "a copy of the second version", copyOf(after), 9090)
		}
	}
}

// The first deploy after an update of the platform finds a Service and a policy written with the number.
func TestPortChange_OverARouteWrittenByNumber(t *testing.T) {
	c, ctx := newFakeClient(), context.Background()
	before := mustRender(t, webOnPort(8080), newResolver())
	mustApply(t, c, before)
	service := appServiceNow(t, c, minimalApp())
	service.Spec.Ports[0].TargetPort = intstr.FromInt(8080)
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(ctx, service, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	policy, err := c.GetCRD(ctx, CiliumNetworkPolicyGVR, testNamespace, AppIngressPolicyName("web"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range policy.Object["spec"].(map[string]any)["ingress"].([]any) {
		toPorts := rule.(map[string]any)["toPorts"].([]any)[0].(map[string]any)
		toPorts["ports"] = []any{map[string]any{"port": "8080", "protocol": protocolTCP}}
	}
	if _, err := c.dynamicClient.Resource(CiliumNetworkPolicyGVR).Namespace(testNamespace).Update(ctx, policy, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	requireServed(t, c, "the running copy", copyOf(before), 8080)

	mustApply(t, c, mustRender(t, webOnPort(9090), newResolver()))
	requireServed(t, c, "the running copy", copyOf(before), 8080)
}

// The policies go first, so a Deployment that is then refused must not have shut the running copies off.
func TestPortChange_ARefusedDeploymentLeavesTheOldCopiesReachable(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	before := mustRender(t, webOnPort(8080), newResolver())
	mustApply(t, c, before)
	refused := errors.New("refused")
	failOn(clientset, "update", "deployments", refused)
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, mustRender(t, webOnPort(9090), newResolver())); !errors.Is(err, refused) {
		t.Fatalf("apply = %v, want the refusal", err)
	}
	requireServed(t, c, "the running copy", copyOf(before), 8080)
}

// The copies of the second version never got ready and a third version is refused: the first still serves.
func TestPortChange_ASecondRefusedDeployLeavesTheOldCopiesReachable(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	before := mustRender(t, webOnPort(8080), newResolver())
	mustApply(t, c, before)
	mustApply(t, c, mustRender(t, webOnPort(9090), newResolver()))
	refused := errors.New("refused")
	failOn(clientset, "update", "deployments", refused)
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, mustRender(t, webOnPort(7070), newResolver())); !errors.Is(err, refused) {
		t.Fatalf("apply = %v, want the refusal", err)
	}
	requireServed(t, c, "the running copy", copyOf(before), 8080)
}

func TestPortChange_AFailedRollBackLeavesTheOldCopiesReachable(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	before := mustRender(t, webOnPort(8080), newResolver())
	mustApply(t, c, before)
	mustApply(t, c, mustRender(t, webOnPort(9090), newResolver()))
	refused := errors.New("refused")
	failOn(clientset, "update", "deployments", refused)
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, before); !errors.Is(err, refused) {
		t.Fatalf("roll back = %v, want the refusal", err)
	}
	requireServed(t, c, "the running copy", copyOf(before), 8080)
}

// The Service is the last of the three writes: without it both versions are still reached.
func TestPortChange_ARefusedServiceLeavesEveryCopyReachable(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	before := mustRender(t, webOnPort(8080), newResolver())
	after := mustRender(t, webOnPort(9090), newResolver())
	mustApply(t, c, before)
	refused := errors.New("refused")
	failOn(clientset, "update", "services", refused)
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, after); !errors.Is(err, refused) {
		t.Fatalf("apply = %v, want the refusal", err)
	}
	requireServed(t, c, "the running copy", copyOf(before), 8080)
	requireServed(t, c, "the new copy", copyOf(after), 9090)
}

// A network agent that has just started may not know a pod's port names yet.
func TestAppIngressPolicy_HoldsWhilePortNamesAreNotKnown(t *testing.T) {
	c := newFakeClient()
	workload := mustRender(t, webOnPort(8080), newResolver())
	mustApply(t, c, workload)
	if !admitted(t, c, withoutPortNames(copyOf(workload)), 8080) {
		t.Error("nobody is let in to a copy whose port names are not known")
	}
}

func TestAppIngressPolicy_OpensNoPortButTheHTTPPort(t *testing.T) {
	c := newFakeClient()
	workload := mustRender(t, appWithInternalPorts(6379, 9092), newResolver())
	mustApply(t, c, workload)
	for number, want := range map[int32]bool{8080: true, 6379: false, 9092: false, 80: false, 9999: false} {
		if got := admitted(t, c, copyOf(workload), number); got != want {
			t.Errorf("port %d open = %v, want %v", number, got, want)
		}
	}
}

// Applying the same version again leaves everything as it is, and the sweep of the plan's limits finds nothing to do.
func TestApplyingTheSameVersionAgainChangesNothing(t *testing.T) {
	c, ctx := newFakeClient(), context.Background()
	app := minimalApp()
	workload := mustRender(t, app, newResolver())
	mustApply(t, c, workload)
	service := appServiceNow(t, c, app)
	policy, err := c.GetCRD(ctx, CiliumNetworkPolicyGVR, testNamespace, AppIngressPolicyName("web"))
	if err != nil {
		t.Fatal(err)
	}
	limits, _, err := c.AppliedLimits(ctx, testNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustApply(t, c, workload)
		requireServed(t, c, "the running copy", copyOf(workload), 8080)
	}
	if got := appServiceNow(t, c, app); !reflect.DeepEqual(got, service) {
		t.Errorf("the service changed: %+v, was %+v", got, service)
	}
	again, err := c.GetCRD(ctx, CiliumNetworkPolicyGVR, testNamespace, AppIngressPolicyName("web"))
	if err != nil || !reflect.DeepEqual(again.Object["spec"], policy.Object["spec"]) {
		t.Errorf("the policy changed: %v, %v", again, err)
	}
	if got, _, err := c.AppliedLimits(ctx, testNamespace, app); err != nil || got != limits {
		t.Errorf("limits = %+v, %v, want %+v", got, err, limits)
	}
}

// An internal port keeps its number: its name is a slot, which may hold another port in the next version.
func TestPortChange_ADroppedInternalPortDoesNotMoveAnother(t *testing.T) {
	c := newFakeClient()
	for _, ports := range [][]int{{6379, 9092}, {9092}} {
		mustApply(t, c, mustRender(t, appWithInternalPorts(ports...), newResolver()))
	}
	ports := appServiceNow(t, c, minimalApp()).Spec.Ports
	if last := ports[len(ports)-1]; last.Port != 9092 || last.TargetPort != intstr.FromInt(9092) {
		t.Errorf("port %d of the app reaches %v in a copy of the version before", last.Port, last.TargetPort)
	}
}

// An app without an HTTP port has nothing to name.
func TestAppWithoutAnHTTPPort_KeepsItsServiceNumbers(t *testing.T) {
	c := newFakeClient()
	app := appWithInternalPorts(5432)
	app.Internal, app.Port = true, 0
	mustApply(t, c, mustRender(t, app, newResolver()))
	want := []corev1.ServicePort{{Name: "internal-1", Port: 5432, TargetPort: intstr.FromInt(5432), Protocol: corev1.ProtocolTCP}}
	if got := appServiceNow(t, c, app).Spec.Ports; !reflect.DeepEqual(got, want) {
		t.Errorf("service ports = %+v, want %+v", got, want)
	}
}

// A canary shares the Service with the version that serves, and a switch moves it: both are reached.
func TestCanaryAndSwitchedSlot_AreReachedOnTheirPort(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := minimalApp()
	green := openedCanary(t, c, app, time.Now().Add(time.Hour))
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
		t.Fatal(err)
	}
	blue := readSlotDeployment(t, c, app, SlotBlue).Spec.Template.Spec
	requireServed(t, c, "the version that serves", blue, 8080)
	requireServed(t, c, "the canary", copyOf(green), 8080)

	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("flip: %v", err)
	}
	requireServed(t, c, "the slot switched to", copyOf(green), 8080)
}

// Written in place, the second slot too is reached on the port of each copy.
func TestPortChange_InTheSecondSlotReachesTheOldCopiesAndTheNew(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := webOnPort(8080)
	adoptedBlue(t, c, app)
	inGreen := func(app *apphost.App) *AppWorkload {
		green, err := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
		if err != nil {
			t.Fatal(err)
		}
		return green
	}
	before, after := inGreen(app), inGreen(webOnPort(9090))
	if err := c.ApplyAppSlot(context.Background(), testNamespace, before); err != nil {
		t.Fatal(err)
	}
	if err := c.FlipAppSlot(context.Background(), testNamespace, before, SlotGreen, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("flip: %v", err)
	}
	mustApply(t, c, after)
	if got := appServiceNow(t, c, app).Spec.Selector[slotLabel]; got != string(SlotGreen) {
		t.Errorf("the service selects slot %q, want the second", got)
	}
	requireServed(t, c, "a copy of the first version", copyOf(before), 8080)
	requireServed(t, c, "a copy of the second version", copyOf(after), 9090)
}

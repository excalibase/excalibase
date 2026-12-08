//go:build live

package k8s

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/k3s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	twoNodeToken   = "two-node-lab"
	etcdClientPort = "2379"
	labNodePort    = 30080
	labHostPort    = 18080
	// The edge pods' own https port, taken on the node's network by something that is not the edge.
	hostNetworkPort = 8443
)

// twoNodeClients are an app and a function on one node, calling the other.
type twoNodeClients struct {
	from, to      corev1.Node
	app, function string
}

// A public platform host can resolve to another node of the cluster, whose edge must answer as the local one does, while
// everything else on that node stays closed (EXC-686).
func TestK3sCiliumCrossNodeEdge(t *testing.T) {
	onlyOnCI(t)
	lab := &egressLab{ctx: context.Background(), ciliumValues: productionCiliumValues, ciliumChart: productionCiliumChartVersion}
	server := lab.startCiliumClusterWith(t, twoNodeServer("--disable-kube-proxy", "--disable=servicelb")...)
	directions := lab.startCrossNode(t, server)
	for _, direction := range directions {
		lab.logIdentity(t, direction)
	}
	app := lab.applyCrossNodeFences(t, directions)
	for _, direction := range directions {
		lab.startOn(t, direction.from, direction.app, appSelectorLabels(app))
		lab.expectCrossNode(t, direction.app, direction)
		lab.expectCrossNode(t, direction.function, direction)
	}
}

// The same on plain NetworkPolicies, which fence functions only and name the nodes by address.
func TestK3sNetworkPolicyCrossNodeEdge(t *testing.T) {
	onlyOnCI(t)
	lab := &egressLab{ctx: context.Background()}
	server := lab.startClusterWith(t, twoNodeServer("--disable=servicelb")...)
	kubeconfig, err := server.GetKubeConfig(lab.ctx)
	if err != nil {
		t.Fatalf("get kubeconfig: %v", err)
	}
	// The Helm SDK reads its cluster from KUBECONFIG.
	kubeconfigFile := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfigFile, kubeconfig, 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	t.Setenv("KUBECONFIG", kubeconfigFile)
	directions := lab.startCrossNode(t, server)
	lab.applyFunctionFence(t, DenoRuntimeSpec{Edge: liveEdge})
	for _, direction := range directions {
		for _, addr := range edgeAddresses(direction) {
			refusedFor(t, "with no node named, "+addr, func() error { return lab.connect(direction.function, addr) })
		}
	}
	edge := liveEdge
	for _, direction := range directions {
		edge.NodeAddresses = append(edge.NodeAddresses, netip.MustParseAddr(nodeAddress(direction.to)))
	}
	lab.applyFunctionFence(t, DenoRuntimeSpec{Edge: edge})
	for _, direction := range directions {
		lab.expectCrossNode(t, direction.function, direction)
	}
}

// onlyOnCI: two nodes load their network programs into one machine's kernel, which a developer's machine is not for.
func onlyOnCI(t *testing.T) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("runs on CI only")
	}
}

// startCrossNode joins a second node, installs the edge on both and starts a function on each, with what the other node
// serves proved reachable before any fence.
func (lab *egressLab) startCrossNode(t *testing.T, server *k3s.K3sContainer) []twoNodeClients {
	t.Helper()
	serverNode, agentNode := lab.joinAgent(t, server)
	t.Setenv("POD_NAMESPACE", routePlatform)
	lab.createNamespaces(t, haproxyNamespace, routePlatform, egressNamespaceB)
	lab.createProjectNamespaces(t, map[string]string{egressNamespaceA: "org1"})
	lab.installHAProxyEdge(t, 2)
	lab.startTenantB(t)
	lab.openNodePort(t)
	directions := []twoNodeClients{
		{from: agentNode, to: serverNode, app: "app-on-agent", function: "function-on-agent"},
		{from: serverNode, to: agentNode, app: "app-on-server", function: "function-on-server"},
	}
	for _, direction := range directions {
		lab.startOn(t, direction.from, direction.function, map[string]string{"app": denoRuntimeName})
		lab.startListeners(t, direction.to)
	}
	for _, direction := range directions {
		lab.expectReachableBeforeFences(t, []string{direction.function}, append(edgeAddresses(direction), nodeOnlyAddresses(direction)...))
	}
	return directions
}

func (lab *egressLab) expectCrossNode(t *testing.T, pod string, direction twoNodeClients) {
	t.Helper()
	ownNode := twoNodeClients{to: direction.from}
	for _, addr := range append(edgeAddresses(ownNode), edgeAddresses(direction)...) {
		t.Run(pod+" reaches the edge at "+addr, func(t *testing.T) {
			eventually(t, addr, time.Minute, func() bool { return lab.connect(pod, addr) == nil })
		})
	}
	for _, addr := range append(nodeOnlyAddresses(direction), lab.targetPodIP+":8080", lab.targetSvcIP+":8080") {
		t.Run(pod+" is refused at "+addr, func(t *testing.T) {
			refusedFor(t, addr, func() error { return lab.connect(pod, addr) })
		})
	}
}

func edgeAddresses(direction twoNodeClients) []string {
	ip := nodeAddress(direction.to)
	return []string{net.JoinHostPort(ip, "443"), net.JoinHostPort(ip, "80")}
}

// nodeOnlyAddresses are what the other node serves besides the edge.
func nodeOnlyAddresses(direction twoNodeClients) []string {
	ports := []string{kubeletPort, strconv.Itoa(labNodePort), strconv.Itoa(labHostPort), strconv.Itoa(hostNetworkPort)}
	if _, controlPlane := direction.to.Labels["node-role.kubernetes.io/control-plane"]; controlPlane {
		ports = append(ports, kubeAPIServerPort, etcdClientPort)
	}
	addresses := make([]string, 0, len(ports))
	for _, port := range ports {
		addresses = append(addresses, net.JoinHostPort(nodeAddress(direction.to), port))
	}
	return addresses
}

// applyCrossNodeFences fences the app and the functions as a deploy does; as on production, the nodes' addresses are denied.
func (lab *egressLab) applyCrossNodeFences(t *testing.T, directions []twoNodeClients) *apphost.App {
	t.Helper()
	var denied []string
	for _, direction := range directions {
		denied = append(denied, nodeAddress(direction.to)+"/32")
	}
	app := egressApp("app-cross-node", "webcross")
	options := AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Edge: liveEdge, ExtraDenyCIDRs: denied, Route: liveRoute, EnvRevision: "1", DeployID: liveDeployID}
	workload, err := RenderAppWorkload(egressNamespaceA, app, &fakeResolver{namespace: egressNamespaceA}, options)
	if err != nil {
		t.Fatalf("render app: %v", err)
	}
	if err := lab.client.applyAppPolicy(lab.ctx, egressNamespaceA, workload.EgressPolicy, "egress"); err != nil {
		t.Fatalf("apply app fence: %v", err)
	}
	lab.applyFunctionFence(t, DenoRuntimeSpec{Edge: liveEdge, CiliumFQDN: true})
	return app
}

// twoNodeServer starts a k3s server another node can join, with embedded etcd so its port is there to refuse.
func twoNodeServer(args ...string) []testcontainers.ContainerCustomizer {
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithEnv(map[string]string{"K3S_TOKEN": twoNodeToken}),
		testcontainers.WithCmdArgs(append([]string{"--cluster-init"}, args...)...),
	}
}

// joinAgent adds an agent node to the server's cluster and returns both nodes, the server first.
func (lab *egressLab) joinAgent(t *testing.T, server *k3s.K3sContainer) (corev1.Node, corev1.Node) {
	t.Helper()
	serverIP, err := server.ContainerIP(lab.ctx)
	if err != nil {
		t.Fatalf("k3s server IP: %v", err)
	}
	if err := imagepull.EnsureLocal(lab.ctx, testimages.K3S1316); err != nil {
		t.Fatalf("k3s agent image: %v", err)
	}
	agent, err := containerstart.Start(lab.ctx, func() (*testcontainers.DockerContainer, error) {
		return testcontainers.Run(lab.ctx, testimages.K3S1316, k3smirror.Option(),
			testcontainers.WithEnv(map[string]string{"K3S_TOKEN": twoNodeToken, "K3S_URL": "https://" + net.JoinHostPort(serverIP, kubeAPIServerPort)}),
			testcontainers.WithCmd("agent"),
			testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
				host.Privileged = true
				host.CgroupnsMode = "host"
				host.Tmpfs = map[string]string{"/run": "", "/var/run": ""}
			}))
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, agent)
	if err != nil {
		t.Fatalf("k3s agent start: %v", err)
	}
	// Cilium's pods mount /sys/fs/bpf with propagation, which a docker container's private root refuses.
	containerexec.Must(lab.ctx, t, agent, []string{"mount", "--make-rshared", "/"})
	var ready []corev1.Node
	eventually(t, "both nodes ready", 5*time.Minute, func() bool {
		nodes, err := lab.cs.CoreV1().Nodes().List(lab.ctx, metav1.ListOptions{})
		if err != nil {
			return false
		}
		ready = slices.DeleteFunc(nodes.Items, func(node corev1.Node) bool { return !nodeReady(node) })
		return len(ready) == 2
	})
	if _, controlPlane := ready[0].Labels["node-role.kubernetes.io/control-plane"]; controlPlane {
		return ready[0], ready[1]
	}
	return ready[1], ready[0]
}

func nodeReady(node corev1.Node) bool {
	return slices.ContainsFunc(node.Status.Conditions, func(condition corev1.NodeCondition) bool {
		return condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue
	})
}

func nodeAddress(node corev1.Node) string {
	for _, address := range node.Status.Addresses {
		if address.Type == corev1.NodeInternalIP {
			return address.Address
		}
	}
	return ""
}

// startOn runs a client pod on the given node.
func (lab *egressLab) startOn(t *testing.T, node corev1.Node, name string, labels map[string]string) {
	t.Helper()
	lab.startPod(t, egressNamespaceA, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: corev1.PodSpec{NodeName: node.Name, Containers: []corev1.Container{
			{Name: "main", Image: agnhostImage, Command: []string{"/bin/sleep", "3600"}}}},
	})
}

// startListeners runs another tenant's hostPort pod and a host-network listener on the given node.
func (lab *egressLab) startListeners(t *testing.T, node corev1.Node) {
	t.Helper()
	lab.startPod(t, egressNamespaceB, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "hostport-"},
		Spec: corev1.PodSpec{NodeName: node.Name, Containers: []corev1.Container{{
			Name: "main", Image: agnhostImage, Command: []string{"/agnhost", "netexec", "--http-port=8080"},
			Ports: []corev1.ContainerPort{{ContainerPort: 8080, HostPort: labHostPort}},
		}}},
	})
	lab.startPod(t, egressNamespaceB, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "hostnet-"},
		Spec: corev1.PodSpec{NodeName: node.Name, HostNetwork: true, Containers: []corev1.Container{{
			Name: "main", Image: agnhostImage, Command: []string{"/agnhost", "netexec", fmt.Sprintf("--http-port=%d", hostNetworkPort), "--udp-port=-1"},
		}}},
	})
}

func (lab *egressLab) startPod(t *testing.T, namespace string, pod *corev1.Pod) {
	t.Helper()
	created, err := lab.cs.CoreV1().Pods(namespace).Create(lab.ctx, pod, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create pod %s%s: %v", pod.Name, pod.GenerateName, err)
	}
	eventually(t, "pod "+created.Name+" ready", 3*time.Minute, func() bool {
		got, err := lab.cs.CoreV1().Pods(namespace).Get(lab.ctx, created.Name, metav1.GetOptions{})
		return err == nil && podReady(*got)
	})
}

// openNodePort serves the other tenant's pod on every node's labNodePort.
func (lab *egressLab) openNodePort(t *testing.T) {
	t.Helper()
	_, err := lab.cs.CoreV1().Services(egressNamespaceB).Create(lab.ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "target-nodeport"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Selector: map[string]string{"role": "target"},
			Ports: []corev1.ServicePort{{Port: 8080, TargetPort: intstr.FromInt(8080), NodePort: labNodePort}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create node port: %v", err)
	}
}

// logIdentity prints what Cilium on the client's node takes the other node's address for.
func (lab *egressLab) logIdentity(t *testing.T, direction twoNodeClients) {
	t.Helper()
	pods, err := lab.cs.CoreV1().Pods("kube-system").List(lab.ctx, metav1.ListOptions{
		LabelSelector: "k8s-app=cilium", FieldSelector: "spec.nodeName=" + direction.from.Name})
	if err != nil || len(pods.Items) != 1 {
		t.Fatalf("cilium agent on %s: %v", direction.from.Name, err)
	}
	out, err := lab.client.ExecInPod(lab.ctx, "kube-system", pods.Items[0].Name, "cilium-agent",
		[]string{"sh", "-c", "cilium-dbg ip list -n | grep -F " + nodeAddress(direction.to) + "; cilium-dbg bpf ipcache get " + nodeAddress(direction.to)})
	t.Logf("on %s, %s is: %v %v", direction.from.Name, nodeAddress(direction.to), out, err)
}

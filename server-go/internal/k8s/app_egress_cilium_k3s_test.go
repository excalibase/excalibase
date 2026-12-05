//go:build live

package k8s

import (
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"maps"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/k3s"
	"github.com/testcontainers/testcontainers-go/wait"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/cli"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	// The newest Cilium line whose tested Kubernetes range includes the pinned k3s 1.31.
	ciliumChartVersion = "1.18.14"
	ciliumChartRepo    = "https://helm.cilium.io"
	egressClientNoDeny = "client-no-deny"
	kubeletPort        = "10250"
	kubeAPIServerPort  = "6443"
)

// Run with: go test ./internal/k8s/ -tags=integration -run TestK3sCiliumAppEgress -v -count=1 -timeout 25m
func TestK3sCiliumAppEgress(t *testing.T) {
	// Its fence has no deny rules at all, so a refused node proves the world entity excludes it.
	noDeny := map[string]egressClient{egressClientNoDeny: {app: egressApp("app-no-deny", "webnodeny")}}
	lab := newEgressLab(t, (*egressLab).startCiliumCluster, noDeny)
	checks := append(lab.checks(), lab.nodeChecks()...)
	runEgressChecks(t, lab, checks, lab.applyCiliumPolicies)
}

func (lab *egressLab) nodeChecks() []egressCheck {
	kubelet := net.JoinHostPort(lab.nodeIP, kubeletPort)
	apiServer := net.JoinHostPort(lab.nodeIP, kubeAPIServerPort)
	return []egressCheck{
		{name: "the node's kubelet is refused", pod: egressClientWithDB, addr: kubelet, control: true},
		{name: "the node's API server port is refused", pod: egressClientWithDB, addr: apiServer, control: true},
		{name: "the node's kubelet is refused with no deny rules", pod: egressClientNoDeny, addr: kubelet, control: true},
		{name: "the node's API server port is refused with no deny rules", pod: egressClientNoDeny, addr: apiServer, control: true},
		{name: "a public address is reachable with no deny rules", pod: egressClientNoDeny, addr: egressPublicAddress, reachable: true, needsInternet: true},
	}
}

// applyCiliumPolicies applies each rendered fence through the same code path a deploy uses.
func (lab *egressLab) applyCiliumPolicies(t *testing.T) {
	t.Helper()
	for pod := range lab.clients {
		policy := lab.render(t, pod).EgressPolicy
		if pod == egressClientNoDeny {
			unstructured.RemoveNestedField(policy.Object, "spec", "egressDeny")
		}
		if err := lab.client.applyAppPolicy(lab.ctx, egressNamespaceA, policy, "egress"); err != nil {
			t.Fatalf("apply policy for %s: %v", pod, err)
		}
	}
}

// startCiliumCluster is k3s with its own CNI and policy controller off, and Cilium installed from its Helm chart.
func (lab *egressLab) startCiliumCluster(t *testing.T) {
	t.Helper()
	lab.startCiliumClusterWith(t)
}

func (lab *egressLab) startCiliumClusterWith(t *testing.T, extra ...testcontainers.ContainerCustomizer) *k3s.K3sContainer {
	t.Helper()
	options := append([]testcontainers.ContainerCustomizer{
		testcontainers.WithCmdArgs("--flannel-backend=none", "--disable-network-policy"),
		// The module waits for a node sync that never comes while no CNI is installed.
		testcontainers.WithWaitStrategyAndDeadline(3*time.Minute, wait.ForLog("k3s is up and running").WithStartupTimeout(3*time.Minute)),
	}, extra...)
	if err := imagepull.EnsureLocal(lab.ctx, testimages.K3S1316); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(lab.ctx, func() (*k3s.K3sContainer, error) {
		return k3s.Run(lab.ctx, testimages.K3S1316, append(options, k3smirror.Option())...)
	}, containerstart.Terminate)
	// Registered before the error check: a container that failed to become ready still runs.
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("k3s start: %v", err)
	}
	// Cilium's pods mount /sys/fs/bpf with propagation, which a docker container's private root refuses.
	containerexec.Must(lab.ctx, t, container, []string{"mount", "--make-rshared", "/"})
	kubeconfig, err := container.GetKubeConfig(lab.ctx)
	if err != nil {
		t.Fatalf("get kubeconfig: %v", err)
	}
	// The Helm SDK reads its cluster from KUBECONFIG.
	kubeconfigFile := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfigFile, kubeconfig, 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	t.Setenv("KUBECONFIG", kubeconfigFile)
	restCfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	lab.useCluster(t, restCfg)
	nodeIP, err := container.ContainerIP(lab.ctx)
	if err != nil {
		t.Fatalf("k3s container IP: %v", err)
	}
	lab.installCilium(t, nodeIP)
	return container
}

func (lab *egressLab) installCilium(t *testing.T, apiServerHost string) {
	t.Helper()
	version := ciliumChartVersion
	if lab.ciliumChart != "" {
		version = lab.ciliumChart
	}
	locate := action.ChartPathOptions{RepoURL: ciliumChartRepo, Version: version}
	chartPath, err := locate.LocateChart("cilium", cli.New())
	if err != nil {
		t.Fatalf("fetch cilium chart %s: %v", version, err)
	}
	values := map[string]interface{}{
		"ipam":           map[string]interface{}{"mode": "kubernetes"},
		"k8sServiceHost": apiServerHost,
		"k8sServicePort": kubeAPIServerPort,
		"operator":       map[string]interface{}{"replicas": 1},
	}
	maps.Copy(values, lab.ciliumValues)
	if err := lab.client.InstallHelmChart(lab.ctx, "kube-system", "cilium", chartPath, values); err != nil {
		t.Fatalf("install cilium: %v", err)
	}
	// Pods only get addresses once CoreDNS, scheduled before any CNI existed, is running on Cilium.
	eventually(t, "CoreDNS ready on Cilium", 5*time.Minute, func() bool {
		coredns, err := lab.cs.AppsV1().Deployments("kube-system").Get(lab.ctx, "coredns", metav1.GetOptions{})
		return err == nil && deploymentAvailable(coredns)
	})
}

func deploymentAvailable(deployment *appsv1.Deployment) bool {
	return deployment.Spec.Replicas != nil && deployment.Status.AvailableReplicas == *deployment.Spec.Replicas
}

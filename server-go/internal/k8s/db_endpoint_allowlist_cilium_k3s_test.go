//go:build live

package k8s

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	allowListNamespace = "org1-allowdb"
	allowListProject   = "allowdb"
	// TEST-NET-1: no client of this test ever has it.
	allowListStranger = "192.0.2.0/24"
)

// bansDBLab is a Cilium cluster without kube-proxy holding one project's
// database pod, its read-write Service and its ingress policy.
type bansDBLab struct {
	lab       *egressLab
	client    *Client
	readWrite *corev1.Service
}

func startBansDBLab(t *testing.T) *bansDBLab {
	t.Helper()
	values := maps.Clone(productionCiliumValues)
	values["bpf"] = map[string]interface{}{"lbSourceRangeAllTypes": true}
	lab := &egressLab{ctx: context.Background(), ciliumValues: values}
	// Without kube-proxy and servicelb, only Cilium can be what enforces the list.
	lab.startCiliumClusterWith(t, testcontainers.WithCmdArgs("--disable-kube-proxy", "--disable=traefik", "--disable=servicelb"))
	lab.nodeIP = nodeInternalIP(lab.ctx, t, lab.cs)
	ctx, client := lab.ctx, lab.client

	if err := client.CreateProjectNamespace(ctx, allowListNamespace, "org1"); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	selector := PostgresInstanceSelector(domain.NewInfraNames(allowListProject))
	runPod(ctx, t, lab.cs, allowListNamespace, "db", selector, []string{"/agnhost", "netexec", "--http-port=5432"})
	readWrite := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: allowListProject + "-postgres-rw", Namespace: allowListNamespace},
		Spec:       corev1.ServiceSpec{Selector: selector, Ports: []corev1.ServicePort{{Port: postgresPort}}},
	}
	if _, err := lab.cs.CoreV1().Services(allowListNamespace).Create(ctx, readWrite, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create read-write service: %v", err)
	}
	if err := client.EnsurePublicDBIngressPolicy(ctx, allowListNamespace, allowListProject, selector, []int{postgresPort}); err != nil {
		t.Fatalf("EnsurePublicDBIngressPolicy: %v", err)
	}
	return &bansDBLab{lab: lab, client: client, readWrite: readWrite}
}

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sCiliumPublicDBAllowList -v -count=1 -timeout 25m
//
// The production datapath (Cilium replacing kube-proxy) drops a source outside
// loadBalancerSourceRanges. There is no load balancer here, so the Service's
// NodePort stands in for the address and bpf.lbSourceRangeAllTypes applies
// the list to it, as Cilium applies it to the MetalLB address in production.
func TestK3sCiliumPublicDBAllowList(t *testing.T) {
	db := startBansDBLab(t)
	lab, ctx, client, readWrite := db.lab, db.lab.ctx, db.client, db.readWrite

	ours := hostNetwork(t, lab.nodeIP)
	spec := PublicDBServiceSpec{
		Name: allowListProject + "-postgres-public", Port: 30500, ReadWriteService: readWrite.Name,
		SharedIPKey: "excalibase-db-edge", ProjectID: allowListProject,
		NodePort: 30500, // DB_EDGE_NODES=all: every node answers the public port itself
	}
	ensure := func(ranges []string) int {
		spec.SourceRanges = ranges
		if err := client.EnsurePublicDBService(ctx, allowListNamespace, spec); err != nil {
			t.Fatalf("EnsurePublicDBService %v: %v", ranges, err)
		}
		got := publicNodePort(t, lab, spec.Name)
		if spec.NodePort != 0 && got != spec.Port {
			t.Fatalf("node port %d, want the public port %d", got, spec.Port)
		}
		return got
	}

	port := ensure(nil)
	eventually(t, "no list admits any source", 90*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })
	port = ensure([]string{allowListStranger, "2001:db8::/32"})
	eventually(t, "a source outside the list is refused", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) != nil })
	stayRefused(t, lab.nodeIP, port, "a source outside the list")
	port = ensure([]string{ours})
	eventually(t, "a listed source is admitted", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })

	spec.NoNodePorts, spec.NodePort = true, 0
	if err := client.EnsurePublicDBService(ctx, allowListNamespace, spec); err != nil {
		t.Fatalf("EnsurePublicDBService without node ports: %v", err)
	}
	svc, err := lab.cs.CoreV1().Services(allowListNamespace).Get(ctx, spec.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read service: %v", err)
	}
	if svc.Spec.Ports[0].NodePort != 0 {
		t.Fatalf("node port %d is still allocated; it would answer outside the list", svc.Spec.Ports[0].NodePort)
	}
	eventually(t, "the released node port stops answering", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) != nil })
	stayRefused(t, lab.nodeIP, port, "the released node port")
}

// hostNetwork is the docker network the node sits on, which holds the address
// this test dials from.
func hostNetwork(t *testing.T, nodeIP string) string {
	t.Helper()
	addr, err := netip.ParseAddr(nodeIP)
	if err != nil {
		t.Fatalf("node IP %q: %v", nodeIP, err)
	}
	prefix, err := addr.Prefix(16)
	if err != nil {
		t.Fatalf("prefix of %s: %v", nodeIP, err)
	}
	return prefix.String()
}

func publicNodePort(t *testing.T, lab *egressLab, name string) int {
	t.Helper()
	svc, err := lab.cs.CoreV1().Services(allowListNamespace).Get(lab.ctx, name, metav1.GetOptions{})
	if err != nil || len(svc.Spec.Ports) == 0 || svc.Spec.Ports[0].NodePort == 0 {
		t.Fatalf("service %s has no node port: %v", name, err)
	}
	return int(svc.Spec.Ports[0].NodePort)
}

func dialNode(nodeIP string, port int) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(nodeIP, strconv.Itoa(port)), 3*time.Second)
	if err != nil {
		return err
	}
	return conn.Close()
}

func stayRefused(t *testing.T, nodeIP string, port int, desc string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if dialNode(nodeIP, port) == nil {
			t.Fatalf("%s reached port %d", desc, port)
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("%s refused on port %d", desc, port)
}

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sCiliumPublicDBBans -v -count=1 -timeout 25m
//
// A ban list is the Service's source ranges read as a deny list through
// service.cilium.io/src-ranges-policy: deny (EXC-923). The banned source must
// be refused and any other admitted, and lifting the last ban must remove the
// annotation, or the next allow list would be read as a deny list.
func TestK3sCiliumPublicDBBans(t *testing.T) {
	db := startBansDBLab(t)
	lab, ctx, client := db.lab, db.lab.ctx, db.client
	ours := hostNetwork(t, lab.nodeIP)
	spec := PublicDBServiceSpec{
		Name: allowListProject + "-postgres-public", Port: 30500, ReadWriteService: db.readWrite.Name,
		SharedIPKey: "excalibase-db-edge", ProjectID: allowListProject, NoNodePorts: false,
	}
	ensure := func(ranges []string, deny bool) int {
		spec.SourceRanges, spec.DenySourceRanges = ranges, deny
		if err := client.EnsurePublicDBService(ctx, allowListNamespace, spec); err != nil {
			t.Fatalf("EnsurePublicDBService %v deny=%v: %v", ranges, deny, err)
		}
		return publicNodePort(t, lab, spec.Name)
	}

	port := ensure(nil, false)
	eventually(t, "no bans admits any source", 90*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })
	port = ensure([]string{allowListStranger}, true)
	eventually(t, "a source that is not banned is admitted", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })
	port = ensure([]string{ours}, true)
	eventually(t, "a banned source is refused", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) != nil })
	stayRefused(t, lab.nodeIP, port, "a banned source")
	port = ensure([]string{allowListStranger}, true)
	eventually(t, "lifting the ban admits the source again", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })
	port = ensure(nil, false)
	eventually(t, "no bans admits any source again", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) == nil })
	if deny, err := client.PublicDBServiceSourceDeny(ctx, allowListNamespace, spec.Name); err != nil || deny {
		t.Fatalf("the deny annotation outlived the last ban: %v, %v", deny, err)
	}
	// An allow list after bans must be read as an allow list.
	port = ensure([]string{allowListStranger}, false)
	eventually(t, "an allow list after the bans refuses a source outside it", 60*time.Second, func() bool { return dialNode(lab.nodeIP, port) != nil })
}

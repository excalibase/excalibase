package k8s

import (
	"context"
	"slices"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func labelledPod(namespace, name, uid string, labels map[string]string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(uid), Labels: labels},
		Spec:       corev1.PodSpec{NodeName: "node-of-" + name},
		Status:     corev1.PodStatus{Phase: phase},
	}
}

func appLabelSet(project, app string) map[string]string {
	return map[string]string{
		"excalibase.io/component": "app", "excalibase.io/app": app, "excalibase.io/project": project,
		"app.kubernetes.io/managed-by": appManagedByValue,
	}
}

func TestAppPods_ListsCustomerAppPodsOnly(t *testing.T) {
	client := newFakeClient(
		labelledPod("ns1", "app-web-1", "u1", appLabelSet("proj-1", "web"), corev1.PodRunning),
		labelledPod("ns2", "app-api-1", "u2", appLabelSet("proj-2", "api"), corev1.PodPending),
		labelledPod("ns1", "pg-1", "u3", map[string]string{"cnpg.io/podRole": "instance"}, corev1.PodRunning),
		labelledPod("ns1", "build-1", "u4", map[string]string{"excalibase.io/app": "web", "excalibase.io/component": "app-build"}, corev1.PodRunning),
		labelledPod("ns1", "deno", "u5", map[string]string{"app": "deno-runtime"}, corev1.PodRunning),
		labelledPod("ns1", "app-old", "u6", appLabelSet("proj-1", "old"), corev1.PodSucceeded),
		labelledPod("ns1", "no-manager", "u8", map[string]string{"excalibase.io/component": "app", "excalibase.io/app": "web", "excalibase.io/project": "proj-1"}, corev1.PodRunning),
		labelledPod("ns1", "no-project", "u9", map[string]string{"excalibase.io/component": "app", "excalibase.io/app": "web", "app.kubernetes.io/managed-by": appManagedByValue}, corev1.PodRunning),
		labelledPod("ns1", "no-app", "u10", map[string]string{"excalibase.io/component": "app", "excalibase.io/project": "proj-1", "app.kubernetes.io/managed-by": appManagedByValue}, corev1.PodRunning),
		labelledPod("ns1", "unowned", "u7", map[string]string{"excalibase.io/component": "app", "excalibase.io/app": "web"}, corev1.PodRunning),
	)
	pods, err := client.AppPods(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, pod := range pods {
		got[pod.UID] = pod.ProjectID + "/" + pod.AppID
	}
	for _, pod := range pods {
		if pod.UID == "u1" && pod.NodeName != "node-of-app-web-1" {
			t.Errorf("the pod's node is kept so a failed node can be named: %+v", pod)
		}
	}
	want := map[string]string{"u1": "proj-1/web", "u2": "proj-2/api"}
	if len(got) != len(want) || got["u1"] != want["u1"] || got["u2"] != want["u2"] {
		t.Fatalf("pods = %v, want %v: only component=app and managed-by, with both ids, not finished", got, want)
	}
}

func TestNodes_ReturnsNameAndInternalIPOfNodes(t *testing.T) {
	node := func(name string, addresses ...corev1.NodeAddress) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Addresses: addresses}}
	}
	client := newFakeClient(
		node("n1", corev1.NodeAddress{Type: corev1.NodeHostName, Address: "n1"}, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}),
		node("n2", corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "1.2.3.4"}),
		node("n3", corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.3"}),
	)
	nodes, err := client.Nodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != "n1" || nodes[0].Address != "10.0.0.1" || nodes[1].Name != "n3" || nodes[1].Address != "10.0.0.3" {
		t.Fatalf("nodes = %+v: internal IPs only, nodes without one skipped", nodes)
	}
}

func TestNodeAddresses_AreEveryNodesInternalAndExternalIPs(t *testing.T) {
	node := func(name string, addresses ...corev1.NodeAddress) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Addresses: addresses}}
	}
	client := newFakeClient(
		node("n1", corev1.NodeAddress{Type: corev1.NodeHostName, Address: "n1"}, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.1"}, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "198.51.100.7"}),
		node("n2", corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "2001:db8::2"}, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "not-an-ip"}),
	)
	got, err := client.NodeAddresses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, address := range got {
		names = append(names, address.String())
	}
	sort.Strings(names)
	if want := []string{"10.0.0.1", "198.51.100.7", "2001:db8::2"}; !slices.Equal(names, want) {
		t.Fatalf("addresses = %v, want %v: host names and unreadable entries are left out", names, want)
	}
}

func TestNodeAddresses_NoNodesIsAnErrorNotAnEmptyProtection(t *testing.T) {
	if _, err := newFakeClient().NodeAddresses(context.Background()); err == nil {
		t.Fatal("a cluster that lists no node protects nobody, and must say so")
	}
}

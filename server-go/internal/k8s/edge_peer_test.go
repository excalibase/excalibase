package k8s

import (
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
)

var testEdge = EdgePeer{
	Namespace: "haproxy-controller",
	Labels:    map[string]string{"app.kubernetes.io/name": "kubernetes-ingress"},
	Ports:     []int{8080, 8443},
}

// The edge rule names the controller's pods by namespace and labels, on their own listener ports only.
func assertCiliumEdgeRule(t *testing.T, rule ciliumEgressRule) {
	t.Helper()
	want := map[string]string{
		"k8s:io.kubernetes.pod.namespace": "haproxy-controller",
		"k8s:app.kubernetes.io/name":      "kubernetes-ingress",
	}
	if len(rule.ToEndpoints) != 1 || !maps.Equal(rule.ToEndpoints[0].MatchLabels, want) {
		t.Errorf("the edge rule must select the edge pods only, got %+v", rule.ToEndpoints)
	}
	assertPorts(t, "edge", rule.ToPorts, ciliumPort{Port: "8080", Protocol: "TCP"}, ciliumPort{Port: "8443", Protocol: "TCP"})
	assertNoAddressPeers(t, rule)
}

func TestEdgePeerCiliumRule(t *testing.T) {
	assertCiliumEdgeRule(t, testEdge.ciliumEgressRule())
}

func TestEdgePeerNotConfigured(t *testing.T) {
	for name, edge := range map[string]EdgePeer{
		"empty":     {},
		"no ports":  {Namespace: "haproxy-controller", Labels: testEdge.Labels},
		"no labels": {Namespace: "haproxy-controller", Ports: testEdge.Ports},
	} {
		if edge.configured() {
			t.Errorf("%s: an incomplete edge must render no rule", name)
		}
	}
	if !testEdge.configured() {
		t.Error("a complete edge must render its rule")
	}
}

func assertNetworkPolicyEdgeRule(t *testing.T, rule networkingv1.NetworkPolicyEgressRule) {
	t.Helper()
	if len(rule.To) != 1 {
		t.Fatalf("the edge rule must have one peer, got %+v", rule.To)
	}
	peer := rule.To[0]
	if peer.IPBlock != nil || peer.NamespaceSelector == nil || peer.PodSelector == nil {
		t.Fatalf("the edge peer must be a namespace and pod selector together, got %+v", peer)
	}
	if !maps.Equal(peer.NamespaceSelector.MatchLabels, map[string]string{"kubernetes.io/metadata.name": "haproxy-controller"}) {
		t.Errorf("namespace selector = %v", peer.NamespaceSelector.MatchLabels)
	}
	if !maps.Equal(peer.PodSelector.MatchLabels, testEdge.Labels) {
		t.Errorf("pod selector = %v", peer.PodSelector.MatchLabels)
	}
	got := map[int32]bool{}
	for _, port := range rule.Ports {
		if port.Protocol == nil || *port.Protocol != "TCP" {
			t.Errorf("edge port %+v must be TCP", port)
		}
		got[port.Port.IntVal] = true
	}
	if len(got) != 2 || !got[8080] || !got[8443] {
		t.Errorf("edge ports = %v, want 8080 and 8443", got)
	}
}

func TestEdgePeerNetworkPolicyRule(t *testing.T) {
	assertNetworkPolicyEdgeRule(t, testEdge.networkPolicyEgressRule())
}

// The rule holds its own copy, so a caller changing its labels later cannot widen a rendered policy.
func TestEdgePeerRulesCopyTheLabels(t *testing.T) {
	edge := EdgePeer{Namespace: "edge", Labels: map[string]string{"app": "edge"}, Ports: []int{8443}}
	rule := edge.networkPolicyEgressRule()
	edge.Labels["app"] = "other"
	if rule.To[0].PodSelector.MatchLabels["app"] != "edge" {
		t.Error("the rendered selector shares the caller's map")
	}
}

// edgeOnNodes is testEdge on a cluster of several nodes, each with the edge on its 80 and 443.
func edgeOnNodes(addresses ...netip.Addr) EdgePeer {
	edge := testEdge
	edge.OnNodes, edge.NodeAddresses = true, addresses
	return edge
}

// Another node's edge is opened by its public ports only: never the node itself, the kubelet, the API or the pods' own ports.
func TestEdgeOnNodesOpensOnlyTheWebPortsOfOtherNodes(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "excalibase-platform")
	options := testRenderOptions
	options.Edge = edgeOnNodes()
	workload, err := RenderAppWorkload(testNamespace, fullApp(), newResolver(), options)
	if err != nil {
		t.Fatalf("RenderAppWorkload: %v", err)
	}
	for name, spec := range map[string]ciliumPolicySpec{
		"app":      egressSpec(t, workload),
		"function": mustDenoCiliumPolicy(t, []string{"api.stripe.com:443"}, edgeOnNodes()),
	} {
		t.Run(name, func(t *testing.T) {
			var rules []ciliumEgressRule
			for _, rule := range spec.Egress {
				if len(rule.ToEntities) != 0 && !slices.Equal(rule.ToEntities, []string{worldEntity}) {
					rules = append(rules, rule)
				}
			}
			want := []ciliumEgressRule{{
				ToEntities: []string{"remote-node"},
				ToPorts:    []ciliumPortRule{{Ports: []ciliumPort{{Port: "80", Protocol: "TCP"}, {Port: "443", Protocol: "TCP"}}}},
			}}
			if !reflect.DeepEqual(rules, want) {
				t.Errorf("node rules = %+v, want %+v", rules, want)
			}
		})
	}
}

// A tunnel app reaches no edge, so it gets no node either.
func TestEdgeOnNodesLeavesATunnelClosed(t *testing.T) {
	options := testRenderOptions
	options.Edge = edgeOnNodes()
	for _, rule := range egressSpec(t, renderTunnel(t, options)).Egress {
		if len(rule.ToEntities) != 0 {
			t.Errorf("a tunnel must not reach a node: %+v", rule)
		}
	}
}

// An edge that is not on the nodes, or is not named at all, opens no node.
func TestEdgeOffNodesOpensNoNode(t *testing.T) {
	for name, edge := range map[string]EdgePeer{
		"off the nodes": {Namespace: testEdge.Namespace, Labels: testEdge.Labels, Ports: testEdge.Ports, NodeAddresses: []netip.Addr{netip.MustParseAddr("203.0.113.7")}},
		"not named":     {OnNodes: true, NodeAddresses: []netip.Addr{netip.MustParseAddr("203.0.113.7")}},
	} {
		for _, rule := range mustDenoCiliumPolicy(t, nil, edge).Egress {
			if len(rule.ToEntities) != 0 {
				t.Errorf("%s: %+v", name, rule)
			}
		}
		for _, rule := range buildDenoEgressPolicy(egressNS, nil, edge, nil).Spec.Egress {
			for _, peer := range rule.To {
				if peer.IPBlock != nil {
					t.Errorf("%s: %+v", name, rule)
				}
			}
		}
	}
}

// A NetworkPolicy knows no nodes, so the operator's node addresses stand in for them, on the same ports.
func TestEdgeOnNodesNetworkPolicyNamesTheAddresses(t *testing.T) {
	edge := edgeOnNodes(netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7"))
	var got []networkingv1.NetworkPolicyEgressRule
	for _, rule := range buildDenoEgressPolicy(egressNS, nil, edge, nil).Spec.Egress {
		if rule.To[0].IPBlock != nil {
			got = append(got, rule)
		}
	}
	want := []networkingv1.NetworkPolicyEgressRule{{
		To: []networkingv1.NetworkPolicyPeer{
			{IPBlock: &networkingv1.IPBlock{CIDR: "203.0.113.7/32"}}, {IPBlock: &networkingv1.IPBlock{CIDR: "2001:db8::7/128"}},
		},
		Ports: []networkingv1.NetworkPolicyPort{tcpPort(80), tcpPort(443)},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("node rules = %+v, want %+v", got, want)
	}
	for _, rule := range buildDenoEgressPolicy(egressNS, nil, edgeOnNodes(), nil).Spec.Egress {
		// A rule with no peer would open every address.
		if len(rule.To) == 0 {
			t.Errorf("no addresses must render no node rule: %+v", rule)
		}
	}
}

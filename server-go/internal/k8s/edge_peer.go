package k8s

import (
	"maps"
	"net/netip"
	"strconv"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EdgePeer names the public edge's pods. A public platform host resolves to a
// node, whose hostPort is translated to an edge pod before any policy sees the
// packet, so a workload reaches the API or an app only through an allow for
// these pods; the node and every other pod stay closed (EXC-558).
type EdgePeer struct {
	Namespace string
	Labels    map[string]string
	// Ports are the pods' own listeners (8080/8443 behind hostPort 80/443).
	Ports []int
	// OnNodes: the edge also answers on 80 and 443 of every other node, which a public host may resolve to (EXC-686).
	OnNodes bool
	// NodeAddresses are those nodes, for a NetworkPolicy: it can only name an address.
	NodeAddresses []netip.Addr
}

// remoteNodeEntity is every node but the pod's own. Cilium matches a node by this, never by its address.
const remoteNodeEntity = "remote-node"

// edgeNodePorts are all of another node a workload may reach. Nothing but the edge may listen on them there.
var edgeNodePorts = []int{80, 443}

func (e EdgePeer) configured() bool {
	return e.Namespace != "" && len(e.Labels) > 0 && len(e.Ports) > 0
}

// ciliumEgressRules open the edge's pods, and the edge of the other nodes: their hostPort is translated there, after this
// node's policy has seen the packet addressed to a node.
func (e EdgePeer) ciliumEgressRules() []ciliumEgressRule {
	if !e.configured() {
		return nil
	}
	rules := []ciliumEgressRule{e.ciliumEgressRule()}
	if e.OnNodes {
		rules = append(rules, ciliumEgressRule{ToEntities: []string{remoteNodeEntity}, ToPorts: []ciliumPortRule{{Ports: ciliumTCPPorts(edgeNodePorts)}}})
	}
	return rules
}

func (e EdgePeer) ciliumEgressRule() ciliumEgressRule {
	selector := map[string]string{podNamespaceKey: e.Namespace}
	for key, value := range e.Labels {
		selector["k8s:"+key] = value
	}
	return ciliumEgressRule{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: selector}},
		ToPorts:     []ciliumPortRule{{Ports: ciliumTCPPorts(e.Ports)}},
	}
}

func ciliumTCPPorts(ports []int) []ciliumPort {
	opened := make([]ciliumPort, 0, len(ports))
	for _, port := range ports {
		opened = append(opened, ciliumPort{Port: strconv.Itoa(port), Protocol: protocolTCP})
	}
	return opened
}

func (e EdgePeer) networkPolicyEgressRules() []networkingv1.NetworkPolicyEgressRule {
	if !e.configured() {
		return nil
	}
	rules := []networkingv1.NetworkPolicyEgressRule{e.networkPolicyEgressRule()}
	if !e.OnNodes || len(e.NodeAddresses) == 0 {
		return rules
	}
	nodes := networkingv1.NetworkPolicyEgressRule{}
	for _, address := range e.NodeAddresses {
		nodes.To = append(nodes.To, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: hostPrefix(address)}})
	}
	for _, port := range edgeNodePorts {
		nodes.Ports = append(nodes.Ports, tcpPort(port))
	}
	return append(rules, nodes)
}

func (e EdgePeer) networkPolicyEgressRule() networkingv1.NetworkPolicyEgressRule {
	ports := make([]networkingv1.NetworkPolicyPort, 0, len(e.Ports))
	for _, port := range e.Ports {
		ports = append(ports, tcpPort(port))
	}
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": e.Namespace}},
			PodSelector:       &metav1.LabelSelector{MatchLabels: maps.Clone(e.Labels)},
		}},
		Ports: ports,
	}
}

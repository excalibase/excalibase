package config

import (
	"fmt"
	"log"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// parseEdgePodPorts reads "8080,8443": the edge pods' own listener ports, behind the node's hostPorts.
func parseEdgePodPorts(raw string) ([]int, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	seen := map[int]bool{}
	var ports []int
	for _, part := range strings.Split(raw, ",") {
		port, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("%q is not a port", part)
		}
		if seen[port] {
			return nil, fmt.Errorf("port %d is given twice", port)
		}
		seen[port] = true
		ports = append(ports, port)
	}
	return ports, nil
}

func envEdgePodPorts(key string) []int {
	ports, err := parseEdgePodPorts(os.Getenv(key))
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return ports
}

// EdgeNodes: the edge also answers on 80 and 443 of every node of a cluster with several (EXC-686).
type EdgeNodes struct {
	Enabled bool
	// Addresses are the nodes' own, for FUNCTION_EGRESS_POLICY=networkpolicy; Cilium knows its nodes.
	Addresses []netip.Addr
}

func envEdgeNodes() EdgeNodes {
	nodes, err := parseEdgeNodes(os.Getenv("EDGE_ON_NODES"), os.Getenv("EDGE_NODE_ADDRESSES"))
	if err != nil {
		log.Fatal(err)
	}
	return nodes
}

func parseEdgeNodes(enabled, addresses string) (EdgeNodes, error) {
	var nodes EdgeNodes
	if raw := strings.TrimSpace(enabled); raw != "" {
		on, err := strconv.ParseBool(raw)
		if err != nil {
			return EdgeNodes{}, fmt.Errorf("EDGE_ON_NODES %q: want true or false", enabled)
		}
		nodes.Enabled = on
	}
	if strings.TrimSpace(addresses) == "" {
		return nodes, nil
	}
	for _, part := range strings.Split(addresses, ",") {
		address, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil || address.Zone() != "" || !address.IsGlobalUnicast() {
			return EdgeNodes{}, fmt.Errorf("EDGE_NODE_ADDRESSES: %q is not a node's address", part)
		}
		if slices.Contains(nodes.Addresses, address) {
			return EdgeNodes{}, fmt.Errorf("EDGE_NODE_ADDRESSES: %s is given twice", address)
		}
		nodes.Addresses = append(nodes.Addresses, address)
	}
	return nodes, nil
}

// EdgeConfigured: functions and apps reach public platform hosts only when the edge pods are named.
func (c AppConfig) EdgeConfigured() bool {
	return c.EdgeNamespace != "" || len(c.EdgePodLabels) > 0 || len(c.EdgePodPorts) > 0
}

// validateEdge: all three or none, since a namespace alone would open every pod in it.
func (c AppConfig) validateEdge() error {
	if len(c.EdgeNodes.Addresses) > 0 && !c.EdgeNodes.Enabled {
		return fmt.Errorf("EDGE_NODE_ADDRESSES needs EDGE_ON_NODES=true")
	}
	if !c.EdgeConfigured() && !c.EdgeNodes.Enabled {
		return nil
	}
	if problems := validation.IsDNS1123Label(c.EdgeNamespace); len(problems) > 0 {
		return fmt.Errorf("EDGE_NAMESPACE %q: %s", c.EdgeNamespace, strings.Join(problems, "; "))
	}
	if len(c.EdgePodLabels) == 0 {
		return fmt.Errorf("EDGE_POD_LABELS is required with EDGE_NAMESPACE: the edge pods' labels")
	}
	if len(c.EdgePodPorts) == 0 {
		return fmt.Errorf("EDGE_POD_PORTS is required with EDGE_NAMESPACE: the edge pods' listener ports")
	}
	return nil
}

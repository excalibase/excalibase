package config

import "fmt"

// EnvDBEdgeNodes names which nodes answer the public database ports.
const EnvDBEdgeNodes = "DB_EDGE_NODES"

// DBEdgeNodesAll publishes each database on every node, at its public port.
const DBEdgeNodesAll = "all"

// The range Kubernetes gives node ports by default.
const (
	nodePortMin = 30000
	nodePortMax = 32767
)

// validateDBEdgeNodes refuses a node port per database where it could not be one, or would
// answer outside a project's allow list: only a Cilium datapath, with lbSourceRangeAllTypes,
// holds a Service's source ranges on its node port.
func (c AppConfig) validateDBEdgeNodes() error {
	switch c.DBEdgeNodes {
	case "":
		return nil
	case DBEdgeNodesAll:
	default:
		return fmt.Errorf("%s=%q: use %q or leave it empty", EnvDBEdgeNodes, c.DBEdgeNodes, DBEdgeNodesAll)
	}
	if c.DBEdgeDatapath != DBEdgeDatapathCilium {
		return fmt.Errorf("%s needs %s=%s", EnvDBEdgeNodes, EnvDBEdgeDatapath, DBEdgeDatapathCilium)
	}
	if c.DBEndpointPorts.Min < nodePortMin || c.DBEndpointPorts.Max > nodePortMax {
		return fmt.Errorf("%s needs the database port range inside the node ports %d-%d, got %d-%d",
			EnvDBEdgeNodes, nodePortMin, nodePortMax, c.DBEndpointPorts.Min, c.DBEndpointPorts.Max)
	}
	return nil
}

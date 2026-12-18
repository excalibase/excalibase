package config

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestDBEdgeNodesNeedCiliumAndNodePortNumbers(t *testing.T) {
	inRange := domain.PortRange{Min: 30000, Max: 30999}
	cases := []struct {
		name     string
		nodes    string
		datapath string
		ports    domain.PortRange
		wantErr  bool
	}{
		{"unset asks nothing", "", "", domain.PortRange{Min: 5000, Max: 5999}, false},
		{"cilium, node port range", DBEdgeNodesAll, DBEdgeDatapathCilium, inRange, false},
		{"a word it does not know", "some", DBEdgeDatapathCilium, inRange, true},
		{"another datapath", DBEdgeNodesAll, "", inRange, true},
		{"below the node ports", DBEdgeNodesAll, DBEdgeDatapathCilium, domain.PortRange{Min: 20000, Max: 20999}, true},
		{"above the node ports", DBEdgeNodesAll, DBEdgeDatapathCilium, domain.PortRange{Min: 32000, Max: 33000}, true},
	}
	for _, tc := range cases {
		cfg := AppConfig{DBEdgeNodes: tc.nodes, DBEdgeDatapath: tc.datapath, DBEndpointPorts: tc.ports}
		if err := cfg.validateDBEdgeNodes(); (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", tc.name, err, tc.wantErr)
		}
	}
}

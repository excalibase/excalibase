package service

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// One copy still runs on one server: free CPU spread over several of them does not hold it, and a restore was
// accepted and failed seconds later (T2, EXC-1070).
func TestADatabaseNoSingleServerCanHoldIsRefused(t *testing.T) {
	node := func(freeMilli int64, tainted bool) k8s.NodeCapacity {
		return k8s.NodeCapacity{AllocatableCPUMilli: 4000, RequestedCPUMilli: 4000 - freeMilli, AllocatableMemBytes: 8 << 30, Tainted: tainted}
	}
	one := config.TierConfig{Instances: 1, CPU: "1", Memory: "1Gi"}
	for name, tc := range map[string]struct {
		nodes   []k8s.NodeCapacity
		refused bool
	}{
		"no server has the CPU":        {[]k8s.NodeCapacity{node(600, false), node(600, false), node(600, false)}, true},
		"only a tainted server has it": {[]k8s.NodeCapacity{node(600, false), node(3000, true), node(600, false)}, true},
		"one server has it":            {[]k8s.NodeCapacity{node(600, false), node(1500, false)}, false},
		"servers that report no size":  {[]k8s.NodeCapacity{{Name: "n1"}}, false},
		"no list of servers to read":   {nil, false},
	} {
		svc, _, kube := setupProvisioningTest(t)
		kube.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 12000, AllocatableMemBytes: 24 << 30, Nodes: tc.nodes}

		err := svc.checkClusterCapacity(one, false)

		if errors.Is(err, ErrNotEnoughCapacity) != tc.refused {
			t.Errorf("%s: err = %v, refused want %v", name, err, tc.refused)
		}
	}
}

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A copy's pod needs its CPU, memory and disk on one server: each found on a different
// server would be accepted and then never scheduled.
func TestANewDatabaseNeedsCPUMemoryAndDiskOnTheSameServer(t *testing.T) {
	const busy = 8000
	server := func(name string, requestedCPU int64) k8s.NodeCapacity {
		return k8s.NodeCapacity{Name: name, AllocatableCPUMilli: busy, AllocatableMemBytes: 64 << 30, RequestedCPUMilli: requestedCPU}
	}
	full := server("cpu-full", busy)
	fullMemory := server("memory-full", 0)
	fullMemory.RequestedMemBytes = fullMemory.AllocatableMemBytes
	cases := map[string]struct {
		nodes   []k8s.NodeCapacity
		rooms   map[string]int64
		copies  int
		refused bool
	}{
		"CPU on one server, disk on another": {
			[]k8s.NodeCapacity{full, server("free", 0)}, map[string]int64{"cpu-full": 50 * gibibyte}, 1, true},
		"memory on one server, disk on another": {
			[]k8s.NodeCapacity{fullMemory, server("free", 0)}, map[string]int64{"memory-full": 50 * gibibyte}, 1, true},
		"one server has all": {
			[]k8s.NodeCapacity{full, server("free", 0)}, map[string]int64{"free": 50 * gibibyte}, 1, false},
		"two copies, only one server has all": {
			[]k8s.NodeCapacity{full, server("free", 0)}, map[string]int64{"cpu-full": 50 * gibibyte, "free": 50 * gibibyte}, 2, true},
		"a server that reports no size is not taken for full": {
			[]k8s.NodeCapacity{{Name: "unsized"}}, map[string]int64{"unsized": 50 * gibibyte}, 1, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupProvisioningTest(t)
			mock.VolumeRoom = c.rooms
			mock.Capacity = k8s.ClusterCapacity{Nodes: c.nodes}

			err := svc.RequireDiskSpread(context.Background(), "tenant",
				config.TierConfig{Instances: c.copies, CPU: "1", Memory: "1Gi", StorageSize: "50Gi"})

			if c.refused != errors.Is(err, ErrNotEnoughCapacity) || (!c.refused && err != nil) {
				t.Fatalf("err = %v, refused want %v", err, c.refused)
			}
		})
	}
}

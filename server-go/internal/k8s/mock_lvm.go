package k8s

import (
	"context"
	"maps"
)

// MockLVM is what the mock answers about the LVM driver's storage.
type MockLVM struct {
	// VolumeGroupBytes answers LVMVolumeGroupBytes; 0 is ErrStorageCapacityUnknown.
	VolumeGroupBytes int64
	// VolumeRoom answers NodeVolumeRoom (per server); nil is "no per-server report", the unchecked case.
	// VolumeRoomErr fails it; VolumeRoomAsked records the class per call.
	VolumeRoom      map[string]int64
	VolumeRoomErr   error
	VolumeRoomAsked []string
	// DiskGrowthStuck answers DiskGrowthFailed per namespace/selector; DiskGrowthErr fails it.
	DiskGrowthStuck map[string]bool
	DiskGrowthErr   error
	// VolumeRoomThen, when set, answers every read after the first: the room that went while a change was checked.
	VolumeRoomThen map[string]int64
	// OnVolumeRoom is called on every room read, so a test can see what is held while it happens.
	OnVolumeRoom func()
	// ClaimHosts answers ClaimNodes, keyed "namespace/cluster": the servers the database's volumes are on.
	ClaimHosts    map[string][]string
	ClaimNodesErr error
}

func (m *MockClient) NodeVolumeRoom(ctx context.Context, storageClass string) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.VolumeRoomAsked = append(m.VolumeRoomAsked, storageClass)
	if m.OnVolumeRoom != nil {
		m.OnVolumeRoom()
	}
	if m.VolumeRoomErr != nil {
		return nil, m.VolumeRoomErr
	}
	if m.VolumeRoomThen != nil && len(m.VolumeRoomAsked) > 1 {
		return maps.Clone(m.VolumeRoomThen), nil
	}
	if m.VolumeRoom == nil {
		return nil, nil
	}
	room := make(map[string]int64, len(m.VolumeRoom))
	for node, bytes := range m.VolumeRoom {
		room[node] = bytes
	}
	return room, nil
}

func (m *MockClient) ClaimNodes(_ context.Context, namespace, clusterName string) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	nodes := map[string]bool{}
	for _, node := range m.ClaimHosts[namespace+"/"+clusterName] {
		nodes[node] = true
	}
	return nodes, m.ClaimNodesErr
}

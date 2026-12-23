package k8s

import "context"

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
}

func (m *MockClient) NodeVolumeRoom(ctx context.Context, storageClass string) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.VolumeRoomAsked = append(m.VolumeRoomAsked, storageClass)
	if m.VolumeRoomErr != nil {
		return nil, m.VolumeRoomErr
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

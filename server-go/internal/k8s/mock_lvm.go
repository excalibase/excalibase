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
	// VolumeRoomThen, when set, answers every read after the first: the room that went while a change was checked.
	VolumeRoomThen map[string]int64
}

func (m *MockClient) NodeVolumeRoom(ctx context.Context, storageClass string) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.VolumeRoomAsked = append(m.VolumeRoomAsked, storageClass)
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

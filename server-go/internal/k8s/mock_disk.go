package k8s

import "context"

func (m *MockClient) GrowClusterVolumes(_ context.Context, namespace, clusterName, size string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "GrowClusterVolumes:"+namespace+"/"+clusterName+"="+size)
	return nil
}

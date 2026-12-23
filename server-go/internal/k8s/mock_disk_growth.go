package k8s

import "context"

// DiskGrowthFailed answers from DiskGrowthStuck.
func (m *MockClient) DiskGrowthFailed(_ context.Context, namespace, selector string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.DiskGrowthStuck[namespace+"/"+selector], m.DiskGrowthErr
}

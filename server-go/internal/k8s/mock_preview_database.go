package k8s

import "context"

func (m *MockClient) WithdrawPreviewDatabase(ctx context.Context, namespace, appID, appName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "WithdrawPreviewDatabase:"+namespace+"/"+appID)
	return nil
}

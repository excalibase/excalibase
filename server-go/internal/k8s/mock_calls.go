package k8s

import "slices"

// CallLog returns a copy of the calls the mock has recorded, read under its lock, for a test that reads them while
// a background sweep still writes.
func (m *MockClient) CallLog() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.Calls)
}

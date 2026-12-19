package k8s

import "context"

// RetryRequestStub records RetryCertificateRequest calls, each as "namespace/name/uid", and
// answers RetryRequestErr.
type RetryRequestStub struct {
	RetriedRequests []string
	RetryRequestErr error
}

// RetryCertificateRequest records the call.
func (m *MockClient) RetryCertificateRequest(_ context.Context, namespace, name, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.RetriedRequests = append(m.RetriedRequests, namespace+"/"+name+"/"+uid)
	return m.RetryRequestErr
}

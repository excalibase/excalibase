package k8s

import (
	"testing"

	"k8s.io/client-go/kubernetes/fake"
)

func TestClientsetIsTheWrappedAPI(t *testing.T) {
	clientset := fake.NewClientset()
	if got := NewClientFromInterfaces(clientset, nil).Clientset(); got != clientset {
		t.Fatalf("got %v", got)
	}
}

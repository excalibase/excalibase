package k8s

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCertificateState_SaysSinceWhenItIsNotReady(t *testing.T) {
	condition := map[string]any{"type": "Ready", "status": "False", "lastTransitionTime": "2026-12-02T10:00:00Z"}
	cert := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{condition}}}}
	if got := certificateState(cert).Since; !got.Equal(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("since %v", got)
	}
}

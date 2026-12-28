package k8s

import (
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// The customer reads why a memory limit is too small, without the renderer's own prefix (EXC-1386).
func TestAMemoryLimitTooSmallForItsVolumesIsWordedForTheCustomer(t *testing.T) {
	err := mountAppScratch(&appsv1.Deployment{Spec: appsv1.DeploymentSpec{}}, corev1.ResourceRequirements{}, 25, []string{"/v"}, "")
	var worded interface{ CustomerSentence() string }
	if !errors.Is(err, ErrRenderApp) || !errors.As(err, &worded) {
		t.Fatalf("no sentence for the customer: %v", err)
	}
	if got := worded.CustomerSentence(); !strings.HasPrefix(got, "25% of the 0 byte memory limit leaves no room") {
		t.Errorf("reads %q", got)
	}
}

package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// An app pod on a node that died stays for the cluster's default 300s unless
// the pod carries its own toleration (BUG-18): the customer's app is down that
// long even though its other replica could have been scheduled at once.
func nodeTolerations(t *testing.T, seconds int) map[string]*int64 {
	t.Helper()
	opts := testRenderOptions
	opts.NodeFailureTolerationSeconds = seconds
	workload, err := RenderAppWorkload(testNamespace, minimalApp(), newResolver(), opts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*int64{}
	for _, toleration := range workload.Deployment.Spec.Template.Spec.Tolerations {
		if toleration.Effect != corev1.TaintEffectNoExecute || toleration.Operator != corev1.TolerationOpExists {
			t.Errorf("unexpected toleration %+v", toleration)
		}
		got[toleration.Key] = toleration.TolerationSeconds
	}
	return got
}

func TestRenderApp_LeavesADeadNodeAfterTheConfiguredSeconds(t *testing.T) {
	for _, seconds := range []int{30, 45} {
		got := nodeTolerations(t, seconds)
		for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
			if got[key] == nil || *got[key] != int64(seconds) {
				t.Errorf("%ds: %s toleration is %v, want %d", seconds, key, got[key], seconds)
			}
		}
		if len(got) != 2 {
			t.Errorf("%ds: %d tolerations, want exactly not-ready and unreachable", seconds, len(got))
		}
	}
}

// Control: with the setting off nothing is rendered, so the cluster default
// applies and the goldens stay as they were.
func TestRenderApp_NoTolerationsWhenTheSettingIsZero(t *testing.T) {
	if got := nodeTolerations(t, 0); len(got) != 0 {
		t.Errorf("tolerations rendered with the setting off: %v", got)
	}
}

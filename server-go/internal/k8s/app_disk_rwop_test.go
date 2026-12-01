package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestDiskClaim_IsReadWriteOncePodWhenAsked(t *testing.T) {
	opts := testRenderOptions
	opts.DiskReadWriteOncePod = true
	workload, err := RenderAppWorkload(testNamespace, diskApp(), newResolver(), opts)
	if err != nil {
		t.Fatal(err)
	}
	modes := workload.Disk.Spec.AccessModes
	if len(modes) != 1 || modes[0] != corev1.ReadWriteOncePod {
		t.Errorf("modes %v: only one pod at all, not one node, may mount a new disk", modes)
	}
}

func TestDiskClaim_StaysReadWriteOnceByDefault(t *testing.T) {
	workload, err := RenderAppWorkload(testNamespace, diskApp(), newResolver(), testRenderOptions)
	if err != nil {
		t.Fatal(err)
	}
	if modes := workload.Disk.Spec.AccessModes; len(modes) != 1 || modes[0] != corev1.ReadWriteOnce {
		t.Errorf("modes %v", modes)
	}
}

func TestDiskClaim_ACopyTargetFollowsTheJobOption(t *testing.T) {
	claim, err := buildAppDiskClaim(testNamespace, diskApp(), apphost.AppDisk{MountPath: "/data", Size: "1Gi", Generation: 1}, "", corev1.ReadWriteOncePod)
	if err != nil {
		t.Fatal(err)
	}
	if claim.Spec.AccessModes[0] != corev1.ReadWriteOncePod {
		t.Errorf("modes %v", claim.Spec.AccessModes)
	}
}

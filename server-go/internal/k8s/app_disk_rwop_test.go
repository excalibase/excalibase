package k8s

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

func TestCreateAppDisk_TheClaimItMakesFollowsTheOption(t *testing.T) {
	for _, onePod := range []bool{true, false} {
		c, clientset := newLifecycleFakeClient()
		runJobsAs(clientset, 0, "")
		app := diskApp()
		opts := testDiskJobs
		opts.ReadWriteOncePod = onePod
		if err := c.CreateAppDisk(context.Background(), testNamespace, app, "excalibase-tenant", opts); err != nil {
			t.Fatal(err)
		}
		claim := diskClaimOf(t, clientset, AppDiskClaimName(app.ID, 0))
		if got := claim.Spec.AccessModes[0]; got != DiskAccessMode(onePod) {
			t.Errorf("one pod %v: the new claim is %v", onePod, got)
		}
	}
}

func TestCopyAppDisk_TheTargetClaimFollowsTheOption(t *testing.T) {
	for _, onePod := range []bool{true, false} {
		c, clientset := newLifecycleFakeClient()
		app := diskApp()
		deployedApp(t, c, app)
		runJobsAs(clientset, 0, "")
		opts := testDiskJobs
		opts.ReadWriteOncePod = onePod
		to := apphost.AppDisk{MountPath: "/data", Size: "500Mi", Generation: 1}
		if err := c.CopyAppDisk(context.Background(), testNamespace, app, to, "excalibase-tenant", opts); err != nil {
			t.Fatal(err)
		}
		claim := diskClaimOf(t, clientset, AppDiskClaimName(app.ID, 1))
		if got := claim.Spec.AccessModes[0]; got != DiskAccessMode(onePod) {
			t.Errorf("one pod %v: the copy's claim is %v", onePod, got)
		}
	}
}

// With ReadWriteOncePod a probe Job would take the claim from a pod that is still starting, or wait
// behind one that is terminating; a usage read is not worth delaying the app.
func TestAppDiskUsage_DoesNotProbeWhileAnAppPodIsSwitching(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobs := runJobsAs(clientset, 0, "")
	pod := appPodObject(app, "web-2")
	pod.Status.Phase = corev1.PodPending
	if _, err := clientset.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := c.AppDiskUsage(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs)
	if !errors.Is(err, ErrAppDiskBusy) || len(*jobs) != 0 {
		t.Fatalf("err %v with %d probe jobs: a pod that is not running yet owns the disk", err, len(*jobs))
	}
}

// A pod that has finished (a pre-deploy run for five minutes, an evicted app pod for good) holds no volume.
func TestAppDiskUsage_AFinishedPodDoesNotMakeTheDiskBusy(t *testing.T) {
	for _, phase := range []corev1.PodPhase{corev1.PodSucceeded, corev1.PodFailed} {
		c, clientset := newLifecycleFakeClient()
		app := diskApp()
		deployedApp(t, c, app)
		jobs := runJobsAs(clientset, 0, "")
		pod := appPodObject(app, "web-done")
		pod.Status.Phase = phase
		if _, err := clientset.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.AppDiskUsage(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs); errors.Is(err, ErrAppDiskBusy) || len(*jobs) != 1 {
			t.Errorf("%s pod: err %v, %d probe jobs, want the probe to run", phase, err, len(*jobs))
		}
	}
}

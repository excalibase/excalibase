package k8s

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func claimStays(t *testing.T, clientset *fake.Clientset, app *apphost.App, generation int) bool {
	t.Helper()
	_, err := clientset.CoreV1().PersistentVolumeClaims(testNamespace).Get(context.Background(), AppDiskClaimName(app.ID, generation), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

// jobsFailAfter lets every disk Job run that long and then fail. It needs synctest's clock.
func jobsFailAfter(t *testing.T, clientset *fake.Clientset, d time.Duration) {
	t.Helper()
	jobs := batchv1.SchemeGroupVersion.WithResource("jobs")
	clientset.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		failed := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job).DeepCopy()
		go func() {
			time.Sleep(d)
			failed.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
			_ = clientset.Tracker().Update(jobs, failed, testNamespace)
		}()
		return false, nil, nil
	})
}

var slowDiskJobs = DiskJobOptions{Image: testDiskJobs.Image, RuntimeClass: testDiskJobs.RuntimeClass, Timeout: time.Minute}

func deployDuringOpening(t *testing.T, c *Client, app *apphost.App, paused bool) {
	time.Sleep(time.Second)
	deployedApp(t, c, app)
	if !paused {
		return
	}
	if err := c.PauseAppWorkload(context.Background(), testNamespace, app.ID); err != nil {
		t.Error(err)
	}
}

// Running or paused, an app keeps the disk it mounts.
func TestCreateAppDisk_AFailedInitKeepsADiskTheAppMounts(t *testing.T) {
	for _, paused := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			c, clientset := newLifecycleFakeClient()
			app := diskApp()
			jobsFailAfter(t, clientset, 5*time.Second)
			go deployDuringOpening(t, c, app, paused)
			if err := c.CreateAppDisk(context.Background(), testNamespace, app, "", slowDiskJobs); !errors.Is(err, ErrAppDiskJob) {
				t.Fatalf("paused %v: err = %v, want ErrAppDiskJob", paused, err)
			}
			if !claimStays(t, clientset, app, 0) {
				t.Errorf("paused %v: the app's disk is not there", paused)
			}
		})
	}
}

func TestCreateAppDisk_AFailedInitKeepsTheDiskWhenItsUseIsUnknown(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	runJobsAs(clientset, 1, "no")
	down := errors.New("the cluster does not answer")
	clientset.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, down })
	err := c.CreateAppDisk(context.Background(), testNamespace, app, "", testDiskJobs)
	if !errors.Is(err, ErrAppDiskJob) || !errors.Is(err, down) {
		t.Errorf("err = %v, want both faults", err)
	}
	if !claimStays(t, clientset, app, 0) {
		t.Error("the disk is not there")
	}
}

func TestCopyAppDisk_AFailureKeepsACopyTheAppMounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, clientset := newLifecycleFakeClient()
		app := diskApp()
		deployedApp(t, c, app)
		jobsFailAfter(t, clientset, 5*time.Second)
		source, err := buildAppDiskClaim(testNamespace, app, *app.Disk, "", corev1.ReadWriteOnce)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := clientset.CoreV1().PersistentVolumeClaims(testNamespace).Create(context.Background(), source, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(time.Second)
			if err := c.RepointAppDisk(context.Background(), testNamespace, app.ID, AppDiskClaimName(app.ID, 1)); err != nil {
				t.Error(err)
			}
		}()
		to := apphost.AppDisk{MountPath: "/data", Size: "1Gi", Generation: 1}
		if err := c.CopyAppDisk(context.Background(), testNamespace, app, to, "", slowDiskJobs); !errors.Is(err, ErrAppDiskJob) {
			t.Fatalf("err = %v, want ErrAppDiskJob", err)
		}
		if !claimStays(t, clientset, app, 1) {
			t.Error("the app's disk is not there")
		}
	})
}

// The app may mount its disk at any moment of the opening. No moment falls on a tick of the job's poll.
func TestCreateAppDisk_KeepsAMountedDiskAtAnyMoment(t *testing.T) {
	for moment := 125 * time.Millisecond; moment <= 7*time.Second; moment += 250 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			c, clientset := newLifecycleFakeClient()
			app := diskApp()
			jobsFailAfter(t, clientset, 5*time.Second)
			var mounted atomic.Bool
			go func() {
				time.Sleep(moment)
				if claimStays(t, clientset, app, 0) {
					deployedApp(t, c, app)
					mounted.Store(true)
				}
			}()
			if err := c.CreateAppDisk(context.Background(), testNamespace, app, "", slowDiskJobs); !errors.Is(err, ErrAppDiskJob) {
				t.Errorf("%s: err = %v, want ErrAppDiskJob", moment, err)
			}
			time.Sleep(time.Minute)
			if stays := claimStays(t, clientset, app, 0); stays != mounted.Load() {
				t.Errorf("%s: mounted %v, the disk is there %v", moment, mounted.Load(), stays)
			}
		})
	}
}

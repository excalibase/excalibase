package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// An app's disk can only grow. An app whose disk is above its plan is not deployed or
// started, a version that runs keeps running, and the disk stays as it is.

const mebibyte = int64(1) << 20

// overPlanDeploy is an app with a deployed 2Gi disk on a plan capped at capBytes.
func overPlanDeploy(t *testing.T, capBytes, usedBytes int64) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App) {
	t.Helper()
	app := sampleDiskApp()
	app.Disk.Size = "2Gi"
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetDiskLimits(fixedDiskLimit{maxBytes: capBytes})
	svc.SetDiskJobs(testDiskJobOptions)
	svc.render.DiskStorageClass = "excalibase-tenant"
	kube.AppDiskUsages = map[string]k8s.AppDiskUsage{
		testDeployNamespace + "/" + app.ID: {UsedBytes: usedBytes, SizeBytes: 2 << 30},
	}
	return svc, deploys, kube, app
}

var testDiskJobOptions = k8s.DiskJobOptions{Image: "busybox@sha256:x", RuntimeClass: "gvisor", Timeout: 1}

func storedDisk(t *testing.T, svc *AppDeployService, app *apphost.App) apphost.AppDisk {
	t.Helper()
	stored, err := svc.apps.Get(app.ProjectID, app.ID)
	if err != nil || stored == nil || stored.Disk == nil {
		t.Fatalf("stored app: %+v, %v", stored, err)
	}
	return *stored.Disk
}

func callIndex(calls []string, prefix string) int {
	return slices.IndexFunc(calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func setAppStatus(f *lifecycleFixture, status string) {
	f.app.Status = status
	setStoredApp(f.svc, f.app)
}

func TestAppDiskStatus_ReportsUsageAgainstTheLimit(t *testing.T) {
	f := diskLifecycleFixture(t)
	f.svc.SetDiskJobs(testDiskJobOptions)
	f.kube.AppDiskUsages = map[string]k8s.AppDiskUsage{f.key(): {UsedBytes: 100 * mebibyte, SizeBytes: 5000 * mebibyte}}

	report, err := f.svc.AppDiskStatus(context.Background(), f.app.ProjectID, f.app.ID)
	if err != nil {
		t.Fatalf("AppDiskStatus: %v", err)
	}
	if report.Size != "5Gi" || report.SizeBytes != 5<<30 || report.PlanMaxBytes != 20<<30 || report.PlanMax != "20Gi" {
		t.Errorf("report = %+v", report)
	}
	if report.UsedBytes == nil || *report.UsedBytes != 100*mebibyte || report.FilesystemBytes == nil || *report.FilesystemBytes != 5000*mebibyte {
		t.Errorf("usage = %v of %v", report.UsedBytes, report.FilesystemBytes)
	}
	if report.OverPlan {
		t.Error("a 5Gi disk on a 20Gi plan is not over it")
	}
	// Not created yet: nothing measured, and not an error.
	f.kube.AppDiskUsages = nil
	report, err = f.svc.AppDiskStatus(context.Background(), f.app.ProjectID, f.app.ID)
	if err != nil || report.UsedBytes != nil {
		t.Fatalf("report %+v, %v; want no usage and no error", report, err)
	}
	f.app.Disk = nil
	setStoredApp(f.svc, f.app)
	if _, err := f.svc.AppDiskStatus(context.Background(), f.app.ProjectID, f.app.ID); !errors.Is(err, ErrAppHasNoDisk) {
		t.Fatalf("err = %v, want ErrAppHasNoDisk", err)
	}
}

// The disk is made (and opened to the image's user) before the workload that mounts it.
func TestDeployApp_CreatesTheDiskBeforeTheWorkload(t *testing.T) {
	svc, deploys, kube, app := overPlanDeploy(t, 20<<30, 0)
	deploy, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("deploy %q: %s", got.Status, got.FailureReason)
	}
	create, apply := callIndex(kube.Calls, "CreateAppDisk:"), callIndex(kube.Calls, "ApplyAppWorkload:")
	if create < 0 || apply < create {
		t.Fatalf("calls = %v, want the disk created before the workload", kube.Calls)
	}
	// Each budget refusal keeps its own sentence: a full budget, another disk being made, a count that failed.
	for _, refusal := range []error{storagebudget.ErrExceeded, storagebudget.ErrBudgetBusy, storagebudget.ErrCountFailed} {
		kube.AppDiskCreateErr = fmt.Errorf("create the disk: %w", refusal)
		kube.AppWorkloads = map[string]*k8s.AppWorkload{}
		deploy, _ = svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
		if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusFailed || !strings.Contains(got.FailureReason, refusal.Error()) {
			t.Errorf("deploy %q %q, want a failure saying %q", got.Status, got.FailureReason, refusal)
		}
		if len(kube.AppWorkloads) != 0 {
			t.Error("nothing may be applied without the disk")
		}
	}
}

// A resume starts on the volume the record names, whatever the Deployment was
// last pointed at: an interrupted move must never leave the app writing to a
// volume the platform would later remove.
func TestResumeApp_MountsTheRecordedDisk(t *testing.T) {
	f := diskLifecycleFixture(t)
	f.app.Disk.Generation = 2
	setAppStatus(f, apphost.StatusStopped)
	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatalf("ResumeApp: %v", err)
	}
	repoint, resume := callIndex(f.kube.Calls, "RepointAppDisk:"+f.key()+"="+k8s.AppDiskClaimName(f.app.ID, 2)), callIndex(f.kube.Calls, "ResumeAppWorkload:")
	if repoint < 0 || resume < repoint {
		t.Fatalf("calls = %v, want the recorded volume mounted before the resume", f.kube.Calls)
	}
}

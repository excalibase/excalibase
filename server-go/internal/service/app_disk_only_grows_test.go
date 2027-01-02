package service

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const aboveThePlan = "the disk is larger than the plan allows: it is 2Gi and the plan allows 1Gi. What is on the disk is kept. Write to support"

// overPlanStart is a 2Gi disk on a 1Gi plan, the app in status.
func overPlanStart(t *testing.T, status string) *lifecycleFixture {
	t.Helper()
	f := diskLifecycleFixture(t)
	f.app.Disk.Size = "2Gi"
	setAppStatus(f, status)
	f.svc.SetDiskJobs(testDiskJobOptions)
	f.svc.SetDiskLimits(fixedDiskLimit{maxBytes: 1 << 30})
	f.kube.AppDiskUsages = map[string]k8s.AppDiskUsage{f.key(): {UsedBytes: 100 * mebibyte, SizeBytes: 2 << 30}}
	return f
}

func diskUntouched(t *testing.T, kube *k8s.MockClient) {
	t.Helper()
	if slices.ContainsFunc(kube.Calls, func(call string) bool {
		return strings.HasPrefix(call, "CopyAppDisk:") || strings.HasPrefix(call, "DeleteOtherAppDisks:") || strings.HasPrefix(call, "RepointAppDisk:")
	}) {
		t.Errorf("the disk was touched: %v", kube.Calls)
	}
}

// The version that runs keeps running: nothing is stopped, applied or changed.
func TestDeployApp_ADiskAboveThePlanIsRefusedAndTheRunningVersionStays(t *testing.T) {
	svc, deploys, kube, app := overPlanDeploy(t, 2<<30, 100*mebibyte)
	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil || deploys.getByID(first.ID).Status != apphost.DeployStatusSucceeded {
		t.Fatalf("first deploy: %v", err)
	}
	running, _ := svc.apps.Get(app.ProjectID, app.ID)
	running.Status = apphost.StatusRunning
	setStoredApp(svc, running)
	svc.SetDiskLimits(fixedDiskLimit{maxBytes: 1 << 30})
	kube.SetAppAvailable(testDeployNamespace+"/"+k8s.AppObjectName(app.Name), 1)
	kube.Calls = nil

	for name, deployAgain := range map[string]func() (*apphost.Deploy, error){
		"a new version": func() (*apphost.Deploy, error) {
			return svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
		},
		"a roll back": func() (*apphost.Deploy, error) {
			return svc.RedeployApp(context.Background(), app.ProjectID, app.ID, first.ID, "dev-1")
		},
	} {
		deploy, err := deployAgain()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusFailed || got.FailureReason != aboveThePlan {
			t.Errorf("%s: %q %q", name, got.Status, got.FailureReason)
		}
		if status := deploys.appStatusOf(app.ID); status != apphost.StatusRunning {
			t.Errorf("%s: the app reads %q", name, status)
		}
	}
	if callIndex(kube.Calls, "PauseAppWorkload:") >= 0 || callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Errorf("calls = %v, want the running version left alone", kube.Calls)
	}
	diskUntouched(t, kube)
	if got := storedDisk(t, svc, app); got.Size != "2Gi" || got.Generation != 0 {
		t.Errorf("stored disk = %+v", got)
	}
}

func TestDeployApp_ADiskAboveThePlanLeavesAStoppedAppAsItWas(t *testing.T) {
	for _, status := range []string{apphost.StatusStopped, apphost.StatusFailed, apphost.StatusCreated} {
		svc, deploys, kube, app := overPlanDeploy(t, 1<<30, 100*mebibyte)
		app.Status = status
		setStoredApp(svc, app)
		deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
		if err != nil {
			t.Fatal(err)
		}
		if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusFailed || got.FailureReason != aboveThePlan {
			t.Errorf("%s: %q %q", status, got.Status, got.FailureReason)
		}
		if wrote := deploys.appStatusOf(app.ID); wrote != "" && wrote != status {
			t.Errorf("%s: the app now reads %q", status, wrote)
		}
		diskUntouched(t, kube)
	}
}

func TestResumeApp_ADiskAboveThePlanIsRefusedAndNothingIsTouched(t *testing.T) {
	for _, status := range []string{apphost.StatusStopped, apphost.StatusFailed} {
		f := overPlanStart(t, status)
		_, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1")
		if !errors.Is(err, apphost.ErrDiskAbovePlan) || err.Error() != aboveThePlan {
			t.Fatalf("%s: err = %v", status, err)
		}
		if f.status() != status || callIndex(f.kube.Calls, "ResumeAppWorkload:") >= 0 {
			t.Errorf("status %s, calls %v; want it left %s", f.status(), f.kube.Calls, status)
		}
		diskUntouched(t, f.kube)
		f.svc.SetDiskLimits(fixedDiskLimit{maxBytes: 2 << 30})
		if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil || f.status() != apphost.StatusRunning {
			t.Errorf("%s: with a plan that fits: %v, %s", status, err, f.status())
		}
	}
}

// A start that was cut off reads "resuming": refused, it must end as a paused app and not read so for ever.
func TestResumeApp_ACutOffStartAboveThePlanEndsPaused(t *testing.T) {
	f := overPlanStart(t, apphost.StatusResuming)
	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); !errors.Is(err, apphost.ErrDiskAbovePlan) {
		t.Fatalf("err = %v", err)
	}
	if f.status() != apphost.StatusStopped || callIndex(f.kube.Calls, "PauseAppWorkload:") < 0 {
		t.Errorf("status %s, calls %v; want it paused with its copies stopped", f.status(), f.kube.Calls)
	}
	diskUntouched(t, f.kube)
}

// An unread plan is not a plan that refuses: the app stays as it is.
func TestResumeApp_AnUnreadPlanChangesNothing(t *testing.T) {
	for _, status := range []string{apphost.StatusStopped, apphost.StatusResuming} {
		f := overPlanStart(t, status)
		f.svc.SetDiskLimits(fixedDiskLimit{err: withDetail(ErrOrgTierUnresolved, "tier store down")})
		if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); !errors.Is(err, ErrOrgTierUnresolved) {
			t.Fatalf("err = %v", err)
		}
		if f.status() != status || callIndex(f.kube.Calls, "PauseAppWorkload:") >= 0 {
			t.Errorf("%s: now %s, calls %v", status, f.status(), f.kube.Calls)
		}
	}
}

// What an earlier version left: a start mounts the disk on record, whether a second one is there or not.
func TestResumeApp_AnAppFromBeforeTheRuleStartsOnItsRecordedDisk(t *testing.T) {
	for name, c := range map[string]struct {
		status     string
		generation int
	}{
		"its disk was being changed":  {apphost.StatusStopped, 0},
		"its start was cut off":       {apphost.StatusResuming, 0},
		"its disk was changed before": {apphost.StatusStopped, 2},
	} {
		f := diskLifecycleFixture(t)
		f.app.Disk.Generation = c.generation
		setAppStatus(f, c.status)
		if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil || f.status() != apphost.StatusRunning {
			t.Fatalf("%s: %v, %s", name, err, f.status())
		}
		want := "RepointAppDisk:" + f.key() + "=" + k8s.AppDiskClaimName(f.app.ID, c.generation)
		if at := callIndex(f.kube.Calls, want); at < 0 || callIndex(f.kube.Calls, "ResumeAppWorkload:") < at {
			t.Errorf("%s: calls = %v", name, f.kube.Calls)
		}
	}
}

func TestResizeAppDisk_OnlyGrows(t *testing.T) {
	for _, status := range []string{apphost.StatusRunning, apphost.StatusStopped, apphost.StatusFailed, apphost.StatusCreated} {
		f := diskLifecycleFixture(t)
		setAppStatus(f, status)
		for _, size := range []string{"1Gi", "500Mi", "5119Mi"} {
			if _, err := f.svc.ResizeAppDisk(context.Background(), f.app.ProjectID, f.app.ID, size); !errors.Is(err, ErrAppDiskOnlyGrows) {
				t.Errorf("%s to %s: %v", status, size, err)
			}
		}
		// The sentence must not promise a larger size the plan refuses, and the same rule holds above the plan.
		f.svc.SetDiskLimits(fixedDiskLimit{maxBytes: 1 << 30})
		if _, err := f.svc.ResizeAppDisk(context.Background(), f.app.ProjectID, f.app.ID, "1Gi"); !errors.Is(err, ErrAppDiskOnlyGrows) {
			t.Errorf("%s above the plan: %v", status, err)
		}
		if len(f.kube.Calls) != 0 || storedDisk(t, f.svc, f.app).Size != "5Gi" {
			t.Errorf("%s: a refused change touched the app: %v", status, f.kube.Calls)
		}
	}
}

// Ten starts at once of an app above its plan: every one is refused and no disk is touched.
func TestResumeApp_ManyStartsAtOnceAboveThePlan(t *testing.T) {
	f := overPlanStart(t, apphost.StatusStopped)
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err == nil {
				t.Error("started above the plan")
			}
		})
	}
	all.Wait()
	diskUntouched(t, f.kube)
	if f.status() != apphost.StatusStopped {
		t.Errorf("status = %s", f.status())
	}
}

// An app's disk only grows: no code of the platform asks for a copy onto another disk, or removes one beside it.
func TestNothingMovesAnAppsDisk(t *testing.T) {
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if use, ok := n.(*ast.SelectorExpr); ok && (use.Sel.Name == "CopyAppDisk" || use.Sel.Name == "DeleteOtherAppDisks") {
				t.Errorf("%s uses %s: an app's disk only grows", path, use.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (f *lifecycleFixture) stoppedBy() apphost.StoppedBy {
	app, _ := f.apps.Get(f.app.ProjectID, f.app.ID)
	return app.StoppedBy
}

func (f *lifecycleFixture) stoppedByName(by apphost.StoppedBy) {
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID].StoppedBy = by
}

func TestEveryStopOfAnAppWritesWhoAskedForIt(t *testing.T) {
	ctx := context.Background()
	for by, stop := range map[apphost.StoppedBy]func(*testing.T, *lifecycleFixture) error{
		apphost.StopByOwner: func(_ *testing.T, f *lifecycleFixture) error {
			_, err := f.svc.PauseApp(ctx, f.app.ProjectID, f.app.ID)
			return err
		},
		apphost.StopBySuspension: func(_ *testing.T, f *lifecycleFixture) error {
			_, err := f.svc.StopApp(ctx, f.app.ProjectID, f.app.ID)
			return err
		},
		apphost.StopByCrashGuard: func(_ *testing.T, f *lifecycleFixture) error {
			_, err := f.svc.SuspendForCrashLoop(ctx, f.app.ProjectID, f.app.ID, 11, time.Hour)
			return err
		},
		apphost.StopByCodeCheck: func(_ *testing.T, f *lifecycleFixture) error {
			succeededDeployWith(f, literal("LD_PRELOAD", "/tmp/x.so"))
			_, _, err := f.svc.StopAppLoadingCode(ctx, f.app.ProjectID, f.app.ID)
			return err
		},
		apphost.StopByCredit: func(_ *testing.T, f *lifecycleFixture) error {
			_, err := f.svc.PauseAppForCredit(ctx, f.app.ProjectID, f.app.ID, func() error { return nil })
			return err
		},
		apphost.StopByDeletion: func(_ *testing.T, f *lifecycleFixture) error {
			f.kube.AppResumeErr = k8s.ErrAppRollout // the start that follows fails, so the name can still be read
			f.svc.startAgain(ctx, f.app.ProjectID, f.app.ID)
			return nil
		},
	} {
		t.Run(string(by), func(t *testing.T) {
			f := newLifecycleFixture(t, apphost.StatusRunning)
			if err := stop(t, f); err != nil {
				t.Fatal(err)
			}
			if got := f.stoppedBy(); got != by {
				t.Errorf("stopped by %q, want %q", got, by)
			}
		})
	}
}

// A suspension and a deletion stop all of a project's apps; only the suspension's are started again by a release.
// Another customer's app is not touched.
func TestAProjectStopNamesWhatItStopsForAndLeavesOtherProjectsAlone(t *testing.T) {
	for by, stop := range map[apphost.StoppedBy]func(*AppDeployService, context.Context, string) error{
		apphost.StopBySuspension: (*AppDeployService).SuspendProjectWorkloads,
		apphost.StopByDeletion:   (*AppDeployService).StopProjectWorkloads,
	} {
		t.Run(string(by), func(t *testing.T) {
			f := newLifecycleFixture(t, apphost.StatusRunning)
			other := sampleDeployApp()
			other.ProjectID, other.Status = "proj_other_customer", apphost.StatusRunning
			f.apps.apps[other.ProjectID+"/"+other.ID] = other
			if err := stop(f.svc, context.Background(), f.app.ProjectID); err != nil {
				t.Fatal(err)
			}
			if f.status() != apphost.StatusStopped || f.stoppedBy() != by {
				t.Errorf("app is %s by %q", f.status(), f.stoppedBy())
			}
			if other.Status != apphost.StatusRunning || other.StoppedBy != "" {
				t.Errorf("another customer's app is %s by %q", other.Status, other.StoppedBy)
			}
		})
	}
}

func TestOnlyTheOwnerRenamesAnAppThatIsAlreadyPaused(t *testing.T) {
	ctx := context.Background()
	f := newLifecycleFixture(t, apphost.StatusStopped)
	f.stoppedByName(apphost.StopByCredit)
	if _, err := f.svc.StopApp(ctx, f.app.ProjectID, f.app.ID); err != nil || f.stoppedBy() != apphost.StopByCredit {
		t.Errorf("a suspension renamed it to %q, %v", f.stoppedBy(), err)
	}
	if _, err := f.svc.PauseApp(ctx, f.app.ProjectID, f.app.ID); err != nil || f.stoppedBy() != apphost.StopByOwner {
		t.Errorf("the owner's pause left %q, %v", f.stoppedBy(), err)
	}
	if len(f.kube.Calls) != 0 {
		t.Errorf("a paused app was touched in the cluster: %v", f.kube.Calls)
	}
}

// The name is written before the cluster is asked: a pause that stops half way is still its owner's.
func TestAPauseThatStopsHalfWayKeepsItsName(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.kube.AppPodsGoneErr = context.DeadlineExceeded
	if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err == nil {
		t.Fatal("the pods never went")
	}
	if f.status() != apphost.StatusPausing || f.stoppedBy() != apphost.StopByOwner {
		t.Errorf("app is %s by %q", f.status(), f.stoppedBy())
	}
}

// An app that never got a workload runs nothing: the suspension's stop of it is done, also when an earlier stop
// died and left it half paused.
func TestASuspensionsStopOfAnAppNeverDeployedIsDone(t *testing.T) {
	for was, want := range map[string]string{
		apphost.StatusRunning: apphost.StatusRunning, apphost.StatusFailed: apphost.StatusFailed,
		apphost.StatusPausing: apphost.StatusStopped, apphost.StatusCreated: apphost.StatusCreated,
	} {
		t.Run(was, func(t *testing.T) {
			f := newLifecycleFixture(t, was)
			f.kube.AppPauseErr = k8s.ErrAppNotDeployed
			if _, err := f.svc.StopApp(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
				t.Fatalf("StopApp: %v", err)
			}
			if f.status() != want {
				t.Errorf("status = %s, want %s", f.status(), want)
			}
		})
	}
}

type waitingRuntime struct {
	*k8s.MockClient
	waited time.Duration
}

func (r *waitingRuntime) ResumeAppWorkload(ctx context.Context, namespace, appID, appName string, tier domain.TierType, timeout time.Duration) error {
	r.waited = timeout
	return r.MockClient.ResumeAppWorkload(ctx, namespace, appID, appName, tier, timeout)
}

func TestAReleasesStartLeavesWhatSomebodyElseStopped(t *testing.T) {
	for _, by := range []apphost.StoppedBy{apphost.StopByOwner, apphost.StopByCodeCheck, apphost.StopByCredit, "a-stopper-of-tomorrow"} {
		f := newLifecycleFixture(t, apphost.StatusStopped)
		f.stoppedByName(by)
		_, err := f.svc.ResumeApp(apphost.ForRelease(context.Background()), f.app.ProjectID, f.app.ID, "admin")
		if !errors.Is(err, apphost.ErrStoppedByAnother) || f.status() != apphost.StatusStopped || len(f.kube.Calls) != 0 {
			t.Errorf("%s: err = %v, status %s, cluster %v", by, err, f.status(), f.kube.Calls)
		}
		if app, _ := f.apps.Get(f.app.ProjectID, f.app.ID); app.LifecycleFailure != nil {
			t.Errorf("%s: the app says its start failed: %+v", by, app.LifecycleFailure)
		}
		if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "owner"); err != nil || f.status() != apphost.StatusRunning {
			t.Errorf("%s: the owner's own start: %v, %s", by, err, f.status())
		}
	}
}

func TestAReleasesStartOfWhatTheSuspensionStopped(t *testing.T) {
	release := apphost.ForRelease(context.Background())
	for _, by := range []apphost.StoppedBy{"", apphost.StopBySuspension, apphost.StopByCrashGuard, apphost.StopByDeletion} {
		f := newLifecycleFixture(t, apphost.StatusStopped)
		f.stoppedByName(by)
		if _, err := f.svc.ResumeApp(release, f.app.ProjectID, f.app.ID, "admin"); err != nil || f.status() != apphost.StatusRunning {
			t.Errorf("%q: %v, %s", by, err, f.status())
		}
	}

	f := newLifecycleFixture(t, apphost.StatusStopped)
	runtime := &waitingRuntime{MockClient: f.kube}
	f.svc.runtime = runtime
	f.kube.AppResumeErr = k8s.ErrAppRollout
	_, err := f.svc.ResumeApp(release, f.app.ProjectID, f.app.ID, "admin")
	if !errors.Is(err, apphost.ErrStartFailed) || runtime.waited != f.svc.timeout {
		t.Errorf("a first start: %v after %s", err, runtime.waited)
	}
	_, err = f.svc.ResumeApp(release, f.app.ProjectID, f.app.ID, "admin")
	if !errors.Is(err, apphost.ErrStartFailed) || f.status() != apphost.StatusFailed || runtime.waited != secondLook {
		t.Errorf("a later start: %v after %s, %s", err, runtime.waited, f.status())
	}
}

func TestAReleasesStartWaitsForAProjectUnderRestore(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	f.svc.instances = projectRead{status: string(domain.StatusRestoring)}
	_, err := f.svc.ResumeApp(apphost.ForRelease(context.Background()), f.app.ProjectID, f.app.ID, "admin")
	if !errors.Is(err, apphost.ErrProjectNotYet) || errors.Is(err, apphost.ErrStartFailed) || len(f.kube.Calls) != 0 {
		t.Errorf("err = %v, cluster %v", err, f.kube.Calls)
	}
}

// What cannot be written is not stopped: the cluster is left alone and the caller hears it.
func TestAStopThatCannotBeWrittenLeavesTheAppRunning(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	full := errors.New("no space left on device")
	f.svc.apps = stopRefused{f.apps, full}
	if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); !errors.Is(err, full) {
		t.Fatalf("err = %v", err)
	}
	if f.status() != apphost.StatusRunning || slices.Contains(f.kube.Calls, "PauseAppWorkload:"+f.key()) {
		t.Errorf("status %s, cluster %v", f.status(), f.kube.Calls)
	}
}

type stopRefused struct {
	*fakeAppStoreForDeploy
	err error
}

func (s stopRefused) Stop(string, string, []string, apphost.StoppedBy) (*apphost.App, error) {
	return nil, s.err
}

type endsMeanwhile struct {
	*fakeAppStoreForDeploy
	to string
}

// Get answers as asked, and right after it the app's running deploy ends: a failed one is written without the app's lease.
func (s *endsMeanwhile) Get(projectID, id string) (*apphost.App, error) {
	app, err := s.fakeAppStoreForDeploy.Get(projectID, id)
	if s.to != "" {
		s.mu.Lock()
		s.apps[projectID+"/"+id].Status, s.to = s.to, ""
		s.mu.Unlock()
	}
	return app, err
}

// The owner's pause of a paused app may meet the end of its deploy: the app is then stopped, never left half paused.
func TestAPauseThatMeetsTheEndOfADeployStopsTheApp(t *testing.T) {
	for _, ended := range []string{apphost.StatusFailed, apphost.StatusRunning} {
		f := newLifecycleFixture(t, apphost.StatusStopped)
		f.svc.apps = &endsMeanwhile{f.apps, ended}
		if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
			t.Fatal(err)
		}
		if f.status() != apphost.StatusStopped || f.stoppedBy() != apphost.StopByOwner || !slices.Contains(f.kube.Calls, "PauseAppWorkload:"+f.key()) {
			t.Errorf("%s: app is %s by %q, cluster %v", ended, f.status(), f.stoppedBy(), f.kube.Calls)
		}
	}
}

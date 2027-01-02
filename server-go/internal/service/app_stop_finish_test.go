package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// cutOffStops lists its one app as pausing, however it is by the time it is read under the lease.
type cutOffStops struct {
	*fakeAppStoreForDeploy
	app     *apphost.App
	failing error
	looks   int
}

func (s *cutOffStops) ListPausing() ([]*apphost.App, error) {
	s.looks++
	if s.failing != nil {
		return nil, s.failing
	}
	return []*apphost.App{s.app}, nil
}

// cutOffStop is an app whose stop, begun by credit, lost its server.
func cutOffStop(t *testing.T) (*lifecycleFixture, *cutOffStops) {
	t.Helper()
	f := newLifecycleFixture(t, apphost.StatusPausing)
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID].StoppedBy = apphost.StopByCredit
	store := &cutOffStops{fakeAppStoreForDeploy: f.apps, app: f.app}
	f.svc.apps = store
	return f, store
}

func TestFinishCutOffStops_EndsTheStopInTheNameOfWhoeverBeganIt(t *testing.T) {
	f, _ := cutOffStop(t)
	f.svc.FinishCutOffStops(context.Background())
	app, err := f.apps.Get(f.app.ProjectID, f.app.ID)
	if err != nil || app.Status != apphost.StatusStopped || app.StoppedBy != apphost.StopByCredit {
		t.Errorf("the app is %+v %v, want it stopped by credit", app, err)
	}
}

func TestFinishCutOffStops_LooksByItselfUntilStopped(t *testing.T) {
	f, store := cutOffStop(t)
	synctest.Test(t, func(t *testing.T) {
		stop := f.svc.StartStopFinisher(context.Background())
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		stop()
		looked := store.looks
		time.Sleep(time.Hour)
		if looked != 2 || store.looks != looked {
			t.Errorf("%d looks in a minute, %d after the stop, want 2 and none", looked, store.looks-looked)
		}
	})
	if f.status() != apphost.StatusStopped {
		t.Errorf("the app is %s", f.status())
	}
}

// A project or an app with nothing in the cluster has nothing to wait for.
func TestFinishCutOffStops_NothingInTheClusterIsStopped(t *testing.T) {
	for name, empty := range map[string]func(*lifecycleFixture){
		"no namespace": func(f *lifecycleFixture) { f.svc.instances = fakestore.NewInstances() },
		"the namespace is gone": func(f *lifecycleFixture) {
			f.svc.SetNamespaceProber(f.kube) // it knows no such namespace, and what is asked inside is refused
			f.kube.AppPauseErr = errors.New("forbidden")
		},
		"never deployed": func(f *lifecycleFixture) { f.kube.AppPauseErr = k8s.ErrAppNotDeployed },
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := cutOffStop(t)
			empty(f)
			f.svc.FinishCutOffStops(context.Background())
			if f.status() != apphost.StatusStopped {
				t.Errorf("the app is %s", f.status())
			}
		})
	}
}

// Whatever is not a cut-off stop, or cannot be told to be one, is left as it is.
func TestFinishCutOffStops_LeavesTheAppAlone(t *testing.T) {
	away := errors.New("the database is away")
	for name, c := range map[string]struct {
		change func(*lifecycleFixture, *cutOffStops)
		want   string
	}{
		"its stop is alive": {func(f *lifecycleFixture, _ *cutOffStops) {
			if _, err := f.svc.holdApp(context.Background(), f.app.ProjectID, f.app.ID, OperationPause); err != nil {
				t.Fatal(err)
			}
		}, apphost.StatusPausing},
		"no place for a lease": {func(f *lifecycleFixture, _ *cutOffStops) {
			f.svc.claimer = &busyPoolClaimer{ProjectOperationClaimer: f.svc.claimer, busy: 1}
		}, apphost.StatusPausing},
		"no lease can be had": {func(f *lifecycleFixture, _ *cutOffStops) { f.svc.claimer = brokenClaimer{} }, apphost.StatusPausing},
		"started meanwhile": {func(f *lifecycleFixture, _ *cutOffStops) {
			f.apps.setStatus(f.app.ProjectID, f.app.ID, apphost.StatusRunning)
		}, apphost.StatusRunning},
		"deleted meanwhile":      {func(f *lifecycleFixture, _ *cutOffStops) { delete(f.apps.apps, f.app.ProjectID+"/"+f.app.ID) }, ""},
		"it cannot be read":      {func(f *lifecycleFixture, _ *cutOffStops) { f.apps.getErr = away }, apphost.StatusPausing},
		"the list is not read":   {func(_ *lifecycleFixture, s *cutOffStops) { s.failing = away }, apphost.StatusPausing},
		"a store without a list": {func(f *lifecycleFixture, _ *cutOffStops) { f.svc.apps = f.apps }, apphost.StatusPausing},
	} {
		t.Run(name, func(t *testing.T) {
			f, store := cutOffStop(t)
			c.change(f, store)
			f.svc.FinishCutOffStops(context.Background())
			if got := f.status(); got != c.want || len(f.kube.Calls) != 0 {
				t.Errorf("the app is %q, the cluster was asked %v; want %q and nothing", got, f.kube.Calls, c.want)
			}
			f.apps.getErr = nil
			if app, _ := f.apps.Get(f.app.ProjectID, f.app.ID); app != nil && app.LifecycleFailure != nil {
				t.Errorf("its page tells of a failure: %+v", app.LifecycleFailure)
			}
		})
	}
}

// Copies that stay keep the app pausing with a reason to read; the next look ends it. A server that ends takes none.
func TestFinishCutOffStops_TriesAgainAndEndsWithItsServer(t *testing.T) {
	f, _ := cutOffStop(t)
	f.kube.AppPodsGoneErr = errors.New("a copy still runs")
	f.svc.FinishCutOffStops(context.Background())
	if app, _ := f.apps.Get(f.app.ProjectID, f.app.ID); app.Status != apphost.StatusPausing || app.LifecycleFailure == nil {
		t.Errorf("the app is %s, its failure %+v", app.Status, app.LifecycleFailure)
	}
	f.kube.AppPodsGoneErr = nil
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	f.svc.FinishCutOffStops(ended)
	if f.status() != apphost.StatusPausing {
		t.Errorf("a server that ends took the app: %s", f.status())
	}
	f.svc.FinishCutOffStops(context.Background())
	if app, _ := f.apps.Get(f.app.ProjectID, f.app.ID); app.Status != apphost.StatusStopped || app.LifecycleFailure != nil {
		t.Errorf("the app is %s, its failure %+v", app.Status, app.LifecycleFailure)
	}
}

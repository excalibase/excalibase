package service

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const appNewName = "shopfront"

// rename changes the stored name and nothing else, as the app's page does.
func (f *servingFixture) rename(name string) {
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	renamed := *f.apps.apps[f.app.ProjectID+"/"+f.app.ID]
	renamed.Name = name
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID] = &renamed
}

func (f *servingFixture) copiesUnder(t *testing.T, name string) int32 {
	t.Helper()
	dep, err := f.cluster.api.AppsV1().Deployments(testDeployNamespace).Get(context.Background(), k8s.AppObjectName(name), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return *dep.Spec.Replicas
}

// wantServedAs is the app reachable at the address of name: its copies run, the address no longer answers the paused
// page and its own domains lead there.
func (f *servingFixture) wantServedAs(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	if copies := f.copiesUnder(t, name); copies != 1 {
		t.Errorf("%d copies run as %s, want 1", copies, name)
	}
	service, err := f.cluster.api.CoreV1().Services(testDeployNamespace).Get(ctx, k8s.AppServiceName(name), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if service.Annotations["excalibase.io/paused-route"] != "" {
		t.Errorf("the address of %s still answers the paused page", name)
	}
	if _, err := f.cluster.api.NetworkingV1().Ingresses(testDeployNamespace).Get(ctx, k8s.AppObjectName(name), metav1.GetOptions{}); err != nil {
		t.Errorf("no public address as %s: %v", name, err)
	}
	if f.routed == nil || f.routed.Name != name || f.routed.ID != f.app.ID {
		t.Errorf("the app's own domains were routed for %+v, want %s", f.routed, name)
	}
	f.wantShownAs(t, name)
}

// wantShownAs is the address people are shown: the one of name.
func (f *servingFixture) wantShownAs(t *testing.T, name string) {
	t.Helper()
	app, err := f.apps.Get(f.app.ProjectID, f.app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := f.svc.AppServedName(context.Background(), app.ProjectID, app.ID, app.Name); err != nil || shown != name {
		t.Errorf("the address shown is that of %q (%v), want %s", shown, err, name)
	}
}

func TestResumeApp_ARenamedAppStartsUnderTheNameItsCopiesCarry(t *testing.T) {
	ctx := context.Background()
	for name, run := range map[string]struct {
		stop    func(*servingFixture) error
		release bool // the start is a release's, not the owner's or credit's
	}{
		"its owner stopped it": {func(f *servingFixture) error {
			_, err := f.svc.PauseApp(ctx, f.app.ProjectID, f.app.ID)
			return err
		}, false},
		"a suspension is released": {func(f *servingFixture) error {
			_, err := f.svc.StopApp(ctx, f.app.ProjectID, f.app.ID)
			return err
		}, true},
		"credits are back": {func(f *servingFixture) error {
			_, err := f.svc.PauseAppForCredit(ctx, f.app.ProjectID, f.app.ID, func() error { return nil })
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			running := f.app.Name
			f.setStatus(apphost.StatusRunning)
			f.rename(appNewName)
			if err := run.stop(f); err != nil {
				t.Fatal(err)
			}
			f.routed = nil
			f.wantShownAs(t, running)
			start := ctx
			if run.release {
				start = apphost.ForRelease(ctx)
			}
			f.resume(t, start)
			f.wantServedAs(t, running)
			app, err := f.apps.Get(f.app.ProjectID, f.app.ID)
			if err != nil || app.Name != appNewName || app.Status != apphost.StatusRunning {
				t.Errorf("the app is %+v (%v), want it running and still named %s", app, err, appNewName)
			}
			f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
			f.wantShownAs(t, appNewName)
		})
	}
}

func TestResumeApp_ARenamedAppStartsWhateverHappenedSince(t *testing.T) {
	for name, tt := range map[string]struct {
		before, after func(*testing.T, *servingFixture)
		served        string
	}{
		"renamed twice":         {before: func(_ *testing.T, f *servingFixture) { f.rename("first"); f.rename(appNewName) }},
		"renamed while stopped": {after: func(_ *testing.T, f *servingFixture) { f.rename(appNewName) }},
		"the server restarted": {
			before: func(_ *testing.T, f *servingFixture) { f.rename(appNewName) },
			after:  func(_ *testing.T, f *servingFixture) { f.startServer() },
		},
		"a start was cut off before": {
			before: func(_ *testing.T, f *servingFixture) { f.rename(appNewName) },
			after:  func(_ *testing.T, f *servingFixture) { f.setStatus(apphost.StatusResuming) },
		},
		"a deploy under the new name failed before it made copies": {before: func(t *testing.T, f *servingFixture) {
			f.cluster.full = true
			f.rename(appNewName)
			f.deploy(t, "", nil, apphost.DeployStatusFailed)
			f.cluster.full = false
		}},
		// The version before was put back under the new name, so that is where the app is served.
		"a deploy under the new name failed and was rolled back": {before: func(t *testing.T, f *servingFixture) {
			f.rename(appNewName)
			f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
		}, served: appNewName},
		"renamed once more after that": {before: func(t *testing.T, f *servingFixture) {
			f.rename(appNewName)
			f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
			f.rename("third")
		}, served: appNewName},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			served := f.app.Name
			if tt.served != "" {
				served = tt.served
			}
			if tt.before != nil {
				tt.before(t, f)
			}
			f.setStatus(apphost.StatusRunning)
			if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
				t.Fatal(err)
			}
			if tt.after != nil {
				tt.after(t, f)
			}
			f.resume(t, context.Background())
			f.wantServedAs(t, served)
		})
	}
}

// Another app may take the name the copies still carry. Each start leaves the other app's copies alone.
func TestResumeApp_ARenamedAppNeverStartsTheAppThatTookItsName(t *testing.T) {
	ctx := context.Background()
	f := newServingFixture(t)
	running := f.app.Name
	f.pause(t)
	f.rename(appNewName)
	other := sampleDeployApp()
	other.ID, other.Status = "app-took-the-name", apphost.StatusStopped
	f.apps.mu.Lock()
	f.apps.apps[other.ProjectID+"/"+other.ID] = other
	f.apps.mu.Unlock()
	if _, err := f.svc.ResumeApp(ctx, other.ProjectID, other.ID, "dev-1"); err == nil {
		t.Error("the other app started, which was never deployed")
	}
	if copies := f.copiesUnder(t, running); copies != 0 {
		t.Fatalf("the other app's start ran %d copies of the renamed one", copies)
	}
	f.resume(t, ctx)
	f.wantServedAs(t, running)
}

// An app that serves from its second slot keeps doing so under its earlier name.
func TestResumeApp_ARenamedAppStartsInTheSlotThatServed(t *testing.T) {
	ctx := context.Background()
	f := newServingFixture(t)
	running := f.app.Name
	deployments := f.cluster.api.AppsV1().Deployments(testDeployNamespace)
	green := f.live(t).DeepCopy()
	green.Name, green.ResourceVersion = k8s.AppSlotDeploymentName(running, k8s.SlotGreen), ""
	if _, err := deployments.Create(ctx, green, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.editLive(t, func(dep *appsv1.Deployment) { zero := int32(0); dep.Spec.Replicas = &zero })
	service := f.service(t)
	service.Annotations["excalibase.io/live-slot"] = string(k8s.SlotGreen)
	if _, err := f.cluster.api.CoreV1().Services(testDeployNamespace).Update(ctx, service, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.pause(t)
	f.rename(appNewName)
	f.resume(t, ctx)
	dep, err := deployments.Get(ctx, green.Name, metav1.GetOptions{})
	if err != nil || *dep.Spec.Replicas != 1 {
		t.Fatalf("the slot that served has %v copies (%v)", dep.Spec.Replicas, err)
	}
	if copies := f.copiesUnder(t, running); copies != 0 {
		t.Errorf("the slot that did not serve runs %d copies", copies)
	}
}

// carriesEarlierName is a runtime whose copies carry an earlier name of the app.
type carriesEarlierName struct {
	*k8s.MockClient
	name string
}

func (r carriesEarlierName) AppWorkloadName(context.Context, string, string, string) (string, error) {
	return r.name, nil
}

// A start that lowers the disk writes the app: the name its copies carry must not take the new one's place.
func TestResumeApp_LoweringTheDiskOfARenamedAppKeepsItsNewName(t *testing.T) {
	f := diskLifecycleFixture(t)
	setAppStatus(f, apphost.StatusStopped)
	f.svc.runtime = carriesEarlierName{f.kube, "earlier"}
	f.svc.SetDiskJobs(testDiskJobOptions)
	f.svc.SetDiskLimits(fixedDiskLimit{maxBytes: 1 << 30})
	f.kube.AppDiskUsages = map[string]k8s.AppDiskUsage{f.key(): {UsedBytes: 100 * mebibyte, SizeBytes: 5 << 30}}
	if _, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	app, err := f.apps.Get(f.app.ProjectID, f.app.ID)
	if err != nil || app.Name != f.app.Name || app.Disk.Size != "1Gi" {
		t.Errorf("stored app %+v (%v), want it still named %s on a 1Gi disk", app, err, f.app.Name)
	}
	if route := f.kube.RestoredRoutes[f.key()]; route == nil || route.Name != "earlier" {
		t.Errorf("routed as %+v, want the name its copies carry", route)
	}
}

// hangsOnName is a cluster that never says which name an app's copies carry.
type hangsOnName struct {
	*k8s.MockClient
	asked []string
}

func (h *hangsOnName) AppWorkloadName(ctx context.Context, _, appID, _ string) (string, error) {
	h.asked = append(h.asked, appID)
	<-ctx.Done()
	return "", ctx.Err()
}

// Only an app whose deploys on record carry another name asks the cluster; every other one is answered without it.
func TestAppServedName_AsksTheClusterOnlyAboutARenamedApp(t *testing.T) {
	entry := func(name, status string) *apphost.Deploy {
		return &apphost.Deploy{Status: status, Spec: apphost.DeploySpec{AppName: name}}
	}
	const was, done, failed = "was", apphost.DeployStatusSucceeded, apphost.DeployStatusFailed
	for name, tt := range map[string]struct {
		history []*apphost.Deploy // oldest first
		asks    bool
	}{
		"never deployed":                          {nil, false},
		"never renamed":                           {[]*apphost.Deploy{entry(appNewName, done)}, false},
		"never renamed, its last deploy failed":   {[]*apphost.Deploy{entry(appNewName, done), entry(appNewName, failed)}, false},
		"renamed and deployed since":              {[]*apphost.Deploy{entry(was, done), entry(appNewName, done)}, false},
		"renamed and not deployed since":          {[]*apphost.Deploy{entry(was, done)}, true},
		"renamed, the deploy since failed":        {[]*apphost.Deploy{entry(was, done), entry(appNewName, failed)}, true},
		"renamed back after a deploy that failed": {[]*apphost.Deploy{entry(appNewName, done), entry(was, failed)}, true},
		"a deploy that recorded no name":          {[]*apphost.Deploy{entry("", done)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLifecycleFixture(t, apphost.StatusRunning)
			cluster := &hangsOnName{MockClient: f.kube}
			f.svc.runtime = cluster
			for i, deploy := range tt.history {
				deploy.ID, deploy.ProjectID, deploy.AppID, deploy.Revision = name+string(rune('a'+i)), f.app.ProjectID, f.app.ID, i+1
			}
			f.svc.deploys = &fakeDeployStore{deploys: tt.history}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			got, err := f.svc.AppServedName(ctx, f.app.ProjectID, f.app.ID, appNewName)
			if asked := len(cluster.asked) > 0; asked != tt.asks || (err != nil) != tt.asks || (!tt.asks && got != appNewName) {
				t.Errorf("asked %t, want %t; %q, %v", asked, tt.asks, got, err)
			}
		})
	}
}

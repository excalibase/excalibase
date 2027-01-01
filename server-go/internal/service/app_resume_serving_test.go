package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// brokenRepository holds an image whose copies never become ready.
const (
	brokenRepository = "ghcr.io/acme/storefront-broken"
	brokenImage      = brokenRepository + ":2"
)

// fakeCluster is the real Kubernetes client on an in-memory API, with room for every deploy.
type fakeCluster struct {
	*k8s.Client
	api *fake.Clientset
	// full leaves no room for a deploy; stuck makes no copy ready, whatever its image; keeps refuses to delete copies.
	full, stuck, keeps bool
	// silent fails every read of the object named, as an API server that does not answer; "*" fails all of them.
	silent string
}

func (c *fakeCluster) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	if c.full {
		return oneNodeCluster(1000, 1<<30, 1000, 1<<30), nil
	}
	return roomyCluster, nil
}

// newFakeCluster starts every copy at once, except those of brokenImage, which never become ready.
func newFakeCluster() *fakeCluster {
	cluster := &fakeCluster{api: fake.NewSimpleClientset(&nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: testDeployRender.RuntimeClass}, Handler: "runsc"})}
	api := cluster.api
	settle := func(action k8stesting.Action) (bool, runtime.Object, error) {
		dep := action.(k8stesting.CreateAction).GetObject().(*appsv1.Deployment)
		want := *dep.Spec.Replicas
		dep.Status = appsv1.DeploymentStatus{Replicas: want, UpdatedReplicas: want, ReadyReplicas: want, AvailableReplicas: want}
		if want > 0 && (cluster.stuck || strings.HasPrefix(dep.Spec.Template.Spec.Containers[0].Image, brokenRepository)) {
			dep.Status = appsv1.DeploymentStatus{Replicas: want + 1, UpdatedReplicas: want, ReadyReplicas: 1, AvailableReplicas: 1}
		}
		return false, nil, nil
	}
	api.PrependReactor("create", "deployments", settle)
	made := 0
	api.PrependReactor("create", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		made++
		action.(k8stesting.CreateAction).GetObject().(*appsv1.Deployment).CreationTimestamp = metav1.Unix(int64(made), 0)
		return false, nil, nil
	})
	api.PrependReactor("update", "deployments", settle)
	kinds := map[schema.GroupVersionResource]string{
		k8s.CiliumNetworkPolicyGVR: "CiliumNetworkPolicyList", k8s.CertificateGVR: "CertificateList",
		k8s.ClusterIssuerGVR: "ClusterIssuerList", k8s.CertificateRequestGVR: "CertificateRequestList",
		k8s.OrderGVR: "OrderList", k8s.ChallengeGVR: "ChallengeList",
	}
	api.PrependReactor("delete", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return cluster.keeps, nil, apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
	})
	api.PrependReactor("get", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if get, ok := action.(k8stesting.GetAction); ok && cluster.silent != "" && (cluster.silent == "*" || cluster.silent == get.GetName()) {
			return true, nil, apierrors.NewServiceUnavailable("the server is currently unable to handle the request")
		}
		return false, nil, nil
	})
	cluster.Client = k8s.NewClientFromInterfaces(api, dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds))
	return cluster
}

// servingFixture is an app on the fake cluster whose first deploy serves on port 8080.
type servingFixture struct {
	svc     *AppDeployService
	apps    *fakeAppStoreForDeploy
	deploys *fakeDeployStore
	cluster *fakeCluster
	app     *apphost.App
	// routed is the app as its own domains were last routed for it.
	routed *apphost.App
}

func newServingFixture(t *testing.T) *servingFixture {
	t.Helper()
	f := newFixtureBeforeItsFirstDeploy()
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	return f
}

func newFixtureBeforeItsFirstDeploy() *servingFixture {
	app := sampleDeployApp()
	f := &servingFixture{app: app, apps: newFakeAppStoreForDeploy(app), deploys: newFakeDeployStore(), cluster: newFakeCluster()}
	f.apps.deploys, f.deploys.appStore = f.deploys, f.apps
	f.startServer()
	return f
}

// startServer is a server with nothing in memory on what the platform and the cluster hold.
func (f *servingFixture) startServer() {
	app, instances := f.app, fakestore.NewInstances()
	instances.Items[app.ProjectID] = &domain.DatabaseInstance{ProjectID: app.ProjectID, Namespace: testDeployNamespace}
	f.svc = NewAppDeployService(f.apps, f.deploys, f.cluster, instances, nil, testDeployRender)
	f.svc.SetImageResolver(&stubResolver{digest: resolvedDigest})
	f.svc.SetPlanTiers(fixedPlan{tier: app.Tier})
	f.svc.SetNamespaceQuotaTiers(quotaTestTiers)
	f.svc.SetProxyGuard(proxyGuardOn(&proxyAudit{})) // as the product always has it
	f.svc.SetDomainSync(func(_ context.Context, _ string, app *apphost.App) error { f.routed = app; return nil })
	f.svc.async = func(run func()) { run() }
	f.svc.timeout = 50 * time.Millisecond
}

// deploy edits the stored app, deploys it and expects how that ends. An empty image keeps the app's.
func (f *servingFixture) deploy(t *testing.T, image string, edit func(*apphost.App), want string) *apphost.Deploy {
	t.Helper()
	f.apps.mu.Lock()
	stored := f.apps.apps[f.app.ProjectID+"/"+f.app.ID]
	if image != "" {
		stored.Image = image
	}
	if edit != nil {
		edit(stored)
	}
	f.apps.mu.Unlock()
	deploy, err := f.svc.DeployApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	return waitForDeployStatus(t, f.deploys, deploy.ID, want)
}

func (f *servingFixture) setStatus(status string) {
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID].Status = status
}

func (f *servingFixture) pause(t *testing.T) {
	t.Helper()
	f.setStatus(apphost.StatusRunning)
	if _, err := f.svc.PauseApp(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
		t.Fatalf("PauseApp: %v", err)
	}
	if copies := *f.live(t).Spec.Replicas; copies != 0 {
		t.Fatalf("%d copies after the pause", copies)
	}
}

func (f *servingFixture) resume(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := f.svc.ResumeApp(ctx, f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatalf("ResumeApp: %v", err)
	}
}

func (f *servingFixture) service(t *testing.T) *corev1.Service {
	t.Helper()
	service, err := f.cluster.api.CoreV1().Services(testDeployNamespace).Get(context.Background(), k8s.AppServiceName(f.app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func (f *servingFixture) editService(t *testing.T, edit func(*corev1.Service)) {
	t.Helper()
	service := f.service(t)
	edit(service)
	if _, err := f.cluster.api.CoreV1().Services(testDeployNamespace).Update(context.Background(), service, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// live is the Deployment the Service sends visitors to.
func (f *servingFixture) live(t *testing.T) *appsv1.Deployment {
	t.Helper()
	slot := k8s.SlotBlue
	if f.service(t).Annotations["excalibase.io/live-slot"] == string(k8s.SlotGreen) {
		slot = k8s.SlotGreen
	}
	dep, err := f.cluster.api.AppsV1().Deployments(testDeployNamespace).Get(context.Background(), k8s.AppSlotDeploymentName(f.app.Name, slot), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

func (f *servingFixture) editLive(t *testing.T, edit func(*appsv1.Deployment)) {
	t.Helper()
	dep := f.live(t)
	edit(dep)
	if _, err := f.cluster.api.AppsV1().Deployments(testDeployNamespace).Update(context.Background(), dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// visitedPort is where the Service sends a visitor, as the cluster finds it: a number is itself, a name is looked up in
// the copies that serve. 0 is nowhere.
func (f *servingFixture) visitedPort(t *testing.T) int32 {
	t.Helper()
	ports := f.service(t).Spec.Ports
	if len(ports) != 1 {
		return 0
	}
	target := ports[0].TargetPort
	if target.Type == intstr.Int {
		return target.IntVal
	}
	listens := f.live(t).Spec.Template.Spec.Containers[0].Ports
	if at := slices.IndexFunc(listens, func(port corev1.ContainerPort) bool { return port.Name == target.StrVal }); at >= 0 {
		return listens[at].ContainerPort
	}
	return 0
}

// wantServed is an app its visitors reach: the Service's targetPort is the port the copies listen on, and both the
// app's public address and its own domains are routed.
func (f *servingFixture) wantServed(t *testing.T, when string, port int32) {
	t.Helper()
	service := f.service(t)
	if listens := f.live(t).Spec.Template.Spec.Containers[0].Ports[0].ContainerPort; listens != port {
		t.Fatalf("%s: the copies listen on port %d, want %d", when, listens, port)
	}
	if visited := f.visitedPort(t); visited != port {
		t.Errorf("%s: the Service sends visitors to port %d, and the copies listen on %d", when, visited, port)
	}
	if _, paused := service.Annotations["excalibase.io/paused-route"]; paused {
		t.Errorf("%s: the app runs and its public address still answers the paused page", when)
	}
	if _, err := f.cluster.api.NetworkingV1().Ingresses(testDeployNamespace).Get(context.Background(), k8s.AppObjectName(f.app.Name), metav1.GetOptions{}); err != nil {
		t.Errorf("%s: the app has no public address: %v", when, err)
	}
	if f.routed == nil || f.routed.Internal || int32(f.routed.Port) != port {
		routed := f.routed
		if routed == nil {
			routed = &apphost.App{}
		}
		t.Errorf("%s: the app's own domains are routed to port %d (internal: %t), want public on port %d", when, routed.Port, routed.Internal, port)
	}
}

func onPort(port int) func(*apphost.App) { return func(app *apphost.App) { app.Port = port } }

func makeInternal(app *apphost.App) {
	app.Internal = true
	app.InternalPorts = []apphost.InternalPort{{Port: 6379, Protocol: apphost.ProtocolTCP}}
}

// failOnPort is a deploy to another port that never gets ready; the version before it is put back and serves.
func (f *servingFixture) failOnPort(t *testing.T, port int) *apphost.Deploy {
	t.Helper()
	failed := f.deploy(t, brokenImage, onPort(port), apphost.DeployStatusFailed)
	if served := f.visitedPort(t); served != 8080 {
		t.Fatalf("after the failed deploy the Service's targetPort is %d, so the version before was not put back", served)
	}
	return failed
}

func TestResumeApp_AfterAFailedDeployServesTheVersionThatRuns(t *testing.T) {
	for name, failed := range map[string]func(*testing.T, *servingFixture){
		"to another port": func(t *testing.T, f *servingFixture) { f.failOnPort(t, 9191) },
		"that made it internal": func(t *testing.T, f *servingFixture) {
			f.deploy(t, brokenImage, makeInternal, apphost.DeployStatusFailed)
		},
		"twice in a row": func(t *testing.T, f *servingFixture) {
			f.failOnPort(t, 9191)
			f.failOnPort(t, 9292)
		},
		"before its copies were made": func(t *testing.T, f *servingFixture) {
			f.cluster.full = true
			f.deploy(t, "", onPort(9191), apphost.DeployStatusFailed)
			f.cluster.full = false
		},
		"whose roll back failed too": func(t *testing.T, f *servingFixture) {
			f.cluster.stuck = true
			deploy := f.deploy(t, brokenImage, onPort(9191), apphost.DeployStatusFailed)
			f.cluster.stuck = false
			if report := deploy.Spec.Report; report == nil || report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackFailed {
				t.Fatalf("the roll back did not fail: %+v", report)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			failed(t, f)
			f.pause(t)
			f.resume(t, context.Background())
			f.wantServed(t, "after pause and resume", 8080)
		})
	}
}

// Everything that starts a stopped app again ends in the same resume.
func TestResumeApp_EveryWayBackServesTheVersionThatRuns(t *testing.T) {
	ctx := context.Background()
	for name, stopAndStart := range map[string]func(*testing.T, *servingFixture) error{
		"a suspension is released": func(t *testing.T, f *servingFixture) error {
			if err := f.svc.SuspendProjectWorkloads(ctx, f.app.ProjectID); err != nil {
				return err
			}
			f.resume(t, apphost.ForRelease(ctx))
			return nil
		},
		"a project deletion is given up": func(_ *testing.T, f *servingFixture) error {
			if err := f.svc.MarkAppsForDeletion(ctx, f.app.ProjectID); err != nil {
				return err
			}
			if err := f.svc.StopProjectWorkloads(ctx, f.app.ProjectID); err != nil {
				return err
			}
			return f.svc.ResumeAppsStoppedForDeletion(ctx, f.app.ProjectID)
		},
		"credits are back": func(t *testing.T, f *servingFixture) error {
			if _, err := f.svc.PauseAppForCredit(ctx, f.app.ProjectID, f.app.ID, func() error { return nil }); err != nil {
				return err
			}
			f.resume(t, ctx)
			return nil
		},
		// The version of the platform before wrote no more than this at a pause.
		"it was paused by an earlier version": func(t *testing.T, f *servingFixture) error {
			f.editLive(t, func(dep *appsv1.Deployment) {
				zero := int32(0)
				dep.Spec.Replicas = &zero
				dep.Annotations["excalibase.io/paused-replicas"] = "1"
			})
			f.setStatus(apphost.StatusStopped)
			f.resume(t, ctx)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			f.failOnPort(t, 9191)
			f.setStatus(apphost.StatusRunning)
			if err := stopAndStart(t, f); err != nil {
				t.Fatal(err)
			}
			f.wantServed(t, "once "+name, 8080)
		})
	}
}

// throughSlots makes the app blue-green and deploys one version for each port; the last serves from the slot given.
func (f *servingFixture) throughSlots(t *testing.T, slot k8s.AppSlot, ports ...int) (last *apphost.Deploy) {
	t.Helper()
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID].DeployStrategy = apphost.StrategyBlueGreen
	for _, port := range ports {
		last = f.deploy(t, "", onPort(port), apphost.DeployStatusSucceeded)
	}
	if live := f.service(t).Annotations["excalibase.io/live-slot"]; live != string(slot) {
		t.Fatalf("the app serves from slot %q, want %q", live, slot)
	}
	return last
}

// A deploy that is on record as failed and still is what runs keeps its own port: the version before it was not put back.
func TestResumeApp_AFailedDeployThatStayedIsServedOnItsOwnPort(t *testing.T) {
	for name, deploy := range map[string]func(*testing.T, *servingFixture) *apphost.Deploy{
		"in place": func(t *testing.T, f *servingFixture) *apphost.Deploy {
			return f.deploy(t, "", onPort(9191), apphost.DeployStatusSucceeded)
		},
		"after its traffic was switched": func(t *testing.T, f *servingFixture) *apphost.Deploy {
			return f.throughSlots(t, k8s.SlotBlue, 8080, 9191)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			stayed := deploy(t, f)
			f.deploys.edit(stayed.ID, func(d *apphost.Deploy) { d.Status = apphost.DeployStatusFailed })
			f.pause(t)
			f.resume(t, context.Background())
			f.wantServed(t, "after pause and resume", 9191)
		})
	}
}

// The slot that serves is asked, not the first one, where the copies of a deploy that failed could not be removed.
func TestResumeApp_AfterAFailedDeployInTheOtherSlotServesTheLiveOne(t *testing.T) {
	f := newServingFixture(t)
	f.throughSlots(t, k8s.SlotGreen, 8080, 8181, 8181)
	f.cluster.keeps = true
	f.deploy(t, brokenImage, onPort(9191), apphost.DeployStatusFailed)
	f.pause(t)
	f.resume(t, context.Background())
	f.wantServed(t, "after pause and resume", 8181)
}

// recordWrongResize is the entry an earlier resume wrote after a failed deploy: settings the app never ran, as succeeded.
func (f *servingFixture) recordWrongResize(t *testing.T, failed *apphost.Deploy) {
	t.Helper()
	now := time.Now()
	resize := *failed
	resize.ID, resize.Kind, resize.Status, resize.FinishedAt = "old-resize", apphost.DeployKindResize, apphost.DeployStatusSucceeded, &now
	if err := f.deploys.RecordResize(&resize); err != nil {
		t.Fatal(err)
	}
}

func TestResumeApp_AnAppAlreadyOnTheWrongPortIsReachableAfterPauseAndResume(t *testing.T) {
	const named = "excalibase.io/app-deploy"
	for name, workload := range map[string]func(*appsv1.Deployment){
		"its workload names its deploy": func(*appsv1.Deployment) {},
		"its workload names none":       func(dep *appsv1.Deployment) { delete(dep.Annotations, named) },
		"the deploy is gone from the history": func(dep *appsv1.Deployment) {
			dep.Annotations[named] = "a-deploy-nobody-knows"
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			f.recordWrongResize(t, f.failOnPort(t, 9191))
			f.editService(t, func(service *corev1.Service) { service.Spec.Ports[0].TargetPort = intstr.FromInt32(9191) })
			f.editLive(t, workload)
			f.pause(t)
			f.resume(t, context.Background())
			f.wantServed(t, "after pause and resume", 8080)
		})
	}
}

// More failures than the recent history holds do not hide the version that runs.
func TestResumeApp_ManyFailedDeploysDoNotHideTheVersionThatRuns(t *testing.T) {
	f := newServingFixture(t)
	failed := f.failOnPort(t, 9191)
	f.deploys.mu.Lock()
	for range recentDeploysScanned {
		again := *failed
		f.deploys.deploys = append(f.deploys.deploys, &again)
	}
	f.deploys.mu.Unlock()
	f.editLive(t, func(dep *appsv1.Deployment) { delete(dep.Annotations, "excalibase.io/app-deploy") })
	f.pause(t)
	f.resume(t, context.Background())
	f.wantServed(t, "after pause and resume", 8080)
}

func (f *servingFixture) setTier(tier domain.TierType) {
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	f.apps.apps[f.app.ProjectID+"/"+f.app.ID].Tier = tier
}

func TestResumeApp_AResizeAfterAFailedDeployRecordsWhatRuns(t *testing.T) {
	f := newServingFixture(t)
	f.failOnPort(t, 9191)
	f.pause(t)
	f.svc.SetPlanTiers(fixedPlan{tier: domain.Standard})
	f.resume(t, context.Background())
	resize := newestEntry(t, f.deploys, f.app)
	if resize.Kind != apphost.DeployKindResize || resize.Config.Port != 8080 || resize.Spec.Port != 8080 ||
		strings.HasPrefix(resize.Image, brokenRepository) || resize.Config.Tier != domain.Standard {
		t.Fatalf("%s entry of %s on port %d at %s, want what runs at the new size", resize.Kind, resize.Image, resize.Config.Port, resize.Config.Tier)
	}
	// The size is on record now, so the next resume writes no second entry.
	f.setTier(domain.Standard)
	f.pause(t)
	f.resume(t, context.Background())
	if again := newestEntry(t, f.deploys, f.app); again.ID != resize.ID {
		t.Fatalf("a resume at the same size wrote %+v", again)
	}
}

// refusedResume resumes an app that cannot start: the customer reads the words given, the app is as it was, and neither
// the cluster nor the history was written.
func (f *servingFixture) refusedResume(t *testing.T, words string) {
	t.Helper()
	before, entries := len(f.cluster.api.Actions()), len(f.deploys.deploys)
	_, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1")
	if said, ok := CustomerWords(err); !ok || !strings.Contains(said, words) {
		t.Errorf("the customer reads %q (%v), want %q", said, err, words)
	}
	if got := f.apps.statusOf(f.app.ProjectID, f.app.ID); got != apphost.StatusStopped {
		t.Errorf("status %s, want it still paused", got)
	}
	for _, action := range f.cluster.api.Actions()[before:] {
		if !slices.Contains([]string{"get", "list"}, action.GetVerb()) {
			t.Errorf("the refused resume did %s %s", action.GetVerb(), action.GetResource().Resource)
		}
	}
	if len(f.deploys.deploys) != entries {
		t.Errorf("the refused resume wrote %+v into the history", newestEntry(t, f.deploys, f.app))
	}
}

func TestResumeApp_AClusterThatDoesNotAnswerLeavesTheAppPaused(t *testing.T) {
	for name, silent := range map[string]string{
		"at all": "*", "about the Service": k8s.AppServiceName("storefront"), "about the Deployment": k8s.AppObjectName("storefront"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newServingFixture(t)
			f.failOnPort(t, 9191)
			f.pause(t)
			f.cluster.silent = silent
			f.refusedResume(t, "try again in a minute")
			f.cluster.silent = ""
			f.resume(t, context.Background())
			f.wantServed(t, "at the next try", 8080)
		})
	}
}

func TestResumeApp_AnAppWhoseDeploymentIsGoneStaysPaused(t *testing.T) {
	f := newServingFixture(t)
	f.failOnPort(t, 9191)
	f.pause(t)
	if err := f.cluster.api.AppsV1().Deployments(testDeployNamespace).Delete(context.Background(), k8s.AppObjectName(f.app.Name), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	f.refusedResume(t, "nothing of this app is there to start")
}

func TestResumeApp_AnAppOfWhichNothingEverStartedSaysSo(t *testing.T) {
	f := newFixtureBeforeItsFirstDeploy()
	f.deploy(t, brokenImage, onPort(9191), apphost.DeployStatusFailed)
	f.pause(t)
	f.refusedResume(t, "no version of this app has started yet")
}

func TestResumeAppsStoppedForDeletion_OneAppThatCannotBeReadDoesNotHoldTheOthers(t *testing.T) {
	ctx := context.Background()
	f := newServingFixture(t)
	other := sampleDeployApp()
	other.ID, other.Name = "app_other1", "backoffice"
	f.apps.mu.Lock()
	f.apps.apps[other.ProjectID+"/"+other.ID] = other
	f.apps.mu.Unlock()
	deploy, err := f.svc.DeployApp(ctx, other.ProjectID, other.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, f.deploys, deploy.ID, apphost.DeployStatusSucceeded)
	f.setStatus(apphost.StatusRunning)
	if _, err := f.apps.Transition(other.ProjectID, other.ID, apphost.AllStatuses(), apphost.StatusRunning); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.MarkAppsForDeletion(ctx, f.app.ProjectID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.StopProjectWorkloads(ctx, f.app.ProjectID); err != nil {
		t.Fatal(err)
	}
	f.cluster.silent = k8s.AppServiceName(f.app.Name)
	for _, want := range []string{apphost.StatusStopped, apphost.StatusRunning} {
		if err := f.svc.ResumeAppsStoppedForDeletion(ctx, f.app.ProjectID); err != nil {
			t.Fatal(err)
		}
		if got := f.apps.statusOf(other.ProjectID, other.ID); got != apphost.StatusRunning {
			t.Fatalf("the other app is %s", got)
		}
		// The app that could not be read keeps its mark, so the next try starts it.
		if got := f.apps.statusOf(f.app.ProjectID, f.app.ID); got != want {
			t.Fatalf("the app is %s, want %s", got, want)
		}
		f.cluster.silent = ""
	}
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	deployTestProject   = "proj-deploy1"
	deployTestApp       = "app_deploy1"
	testDeployNamespace = "ns-proj-deploy1"
)

func sampleDeployApp() *apphost.App {
	secret := "sk_live_should_never_be_stored"
	return &apphost.App{
		ID:        deployTestApp,
		ProjectID: deployTestProject,
		Name:      "storefront",
		Image:     "ghcr.io/acme/storefront:1.4.2",
		Env:       []apphost.EnvVar{{Name: "API_KEY", Kind: apphost.KindLiteral, Value: &secret}},
		Port:      8080,
		Replicas:  1,
		Tier:      domain.Free,
		Status:    apphost.StatusCreated,
	}
}

func newDeployTestService(t *testing.T, app *apphost.App) (*AppDeployService, *fakeDeployStore, *k8s.MockClient) {
	t.Helper()
	appStore := newFakeAppStoreForDeploy(app)
	deployStore := newFakeDeployStore()
	deployStore.appStore = appStore
	kube := k8s.NewMockClient()
	instances := fakestore.NewInstances()
	instances.Items[app.ProjectID] = &domain.DatabaseInstance{
		ProjectID: app.ProjectID, Namespace: testDeployNamespace,
	}
	kube.Capacity = roomyCluster
	svc := NewAppDeployService(appStore, deployStore, kube, instances, nil, testDeployRender)
	svc.SetPlanTiers(fixedPlan{tier: app.Tier})
	svc.SetNamespaceQuotaTiers(quotaTestTiers)
	svc.async = func(f func()) { f() }
	// Every deploy pins its image to a digest, so the registry must answer.
	svc.SetImageResolver(&stubResolver{digest: resolvedDigest})
	return svc, deployStore, kube
}

// roomyCluster has room for anything a test deploys.
var roomyCluster = oneNodeCluster(64000, 256<<30, 0, 0)

// oneNodeCluster is a single schedulable node, accounted the same way cluster-wide and per node.
func oneNodeCluster(cpuMilli, memBytes, requestedCPU, requestedMem int64) k8s.ClusterCapacity {
	return k8s.ClusterCapacity{
		AllocatableCPUMilli: cpuMilli, AllocatableMemBytes: memBytes,
		RequestedCPUMilli: requestedCPU, RequestedMemBytes: requestedMem,
		Nodes: []k8s.NodeCapacity{{Name: "n1", AllocatableCPUMilli: cpuMilli, AllocatableMemBytes: memBytes,
			RequestedCPUMilli: requestedCPU, RequestedMemBytes: requestedMem}},
	}
}

type fixedPlan struct {
	tier domain.TierType
	err  error
}

func (p fixedPlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return p.tier, p.err
}

var testDeployRender = k8s.AppRenderOptions{TmpPercent: 25, RuntimeClass: "gvisor", Route: k8s.AppRouteOptions{
	Domain: "apps.example.com", IngressClass: "haproxy", Issuer: "apps-acme", IngressFromNamespace: "haproxy-controller",
}}

func TestDeployApp_RecordsTheAppURL(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	want := "https://" + app.Name + "-deploy1.apps.example.com"
	if deploy.Spec.URL != want {
		t.Errorf("deploy URL = %q, want %q", deploy.Spec.URL, want)
	}
	if stored := deploys.deploys[0]; stored.Spec.URL != want {
		t.Errorf("stored deploy URL = %q, want %q", stored.Spec.URL, want)
	}
	workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
	if workload == nil || workload.Ingress == nil || workload.Ingress.Spec.Rules[0].Host != app.Name+"-deploy1.apps.example.com" {
		t.Fatal("the ingress for the recorded URL should have been applied")
	}
}

func TestDeployApp_FailsWhenTheAppHasNoHostname(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	svc.render.Route.Domain = ""

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "app domain") {
		t.Fatalf("want a failed deploy naming the missing domain, got %q: %s", deploy.Status, deploy.FailureReason)
	}
	if len(kube.AppWorkloads) != 0 {
		t.Error("nothing may be applied for an app with no hostname")
	}
}

func rolloutKey(app *apphost.App, namespace string) string {
	return namespace + "/" + k8s.AppObjectName(app.Name)
}

func TestDeployApp_Success(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	namespace := testDeployNamespace

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	deploy := deploys.getByID(returned.ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status: got %q want %q (reason: %s)", deploy.Status, apphost.DeployStatusSucceeded, deploy.FailureReason)
	}
	if deploy.FinishedAt == nil {
		t.Error("a succeeded deploy must record when it finished")
	}
	if deploy.Revision != 1 {
		t.Errorf("revision: got %d want 1", deploy.Revision)
	}
	if _, ok := kube.AppWorkloads[rolloutKey(app, namespace)]; !ok {
		t.Error("the workload should have been applied")
	}
}

func TestDeployApp_RunsUnderTheConfiguredRuntimeClass(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)

	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
	if workload == nil {
		t.Fatal("the workload should have been applied")
	}
	if got := workload.Deployment.Spec.Template.Spec.RuntimeClassName; got == nil || *got != "gvisor" {
		t.Fatalf("runtimeClassName = %v, want gvisor", got)
	}
}

func TestDeployApp_AppliesTheConfiguredExtraDenyRanges(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	svc.render.ExtraDenyCIDRs = []string{"203.0.113.9/32"}

	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
	if workload == nil || workload.EgressPolicy == nil {
		t.Fatal("the workload and its egress policy should have been applied")
	}
	if !strings.Contains(fmt.Sprint(workload.EgressPolicy.Object["spec"]), "203.0.113.9/32") {
		t.Errorf("APP_EGRESS_EXTRA_DENY_CIDRS must reach the egress policy, got %v", workload.EgressPolicy.Object["spec"])
	}
}

func TestDeployApp_ImagePullFailure(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	namespace := testDeployNamespace
	kube.AppRolloutErr[rolloutKey(app, namespace)] = fmt.Errorf("%w: storefront ImagePullBackOff: back-off pulling image", k8s.ErrAppRollout)

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	deploy := deploys.getByID(returned.ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", deploy.Status)
	}
	if deploy.FailureReason != deployFailureSentences[domain.FailureImage] {
		t.Errorf("failure reason should name it: %q", deploy.FailureReason)
	}
}

func TestDeployApp_CrashLoop(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	namespace := testDeployNamespace
	kube.AppRolloutErr[rolloutKey(app, namespace)] = fmt.Errorf("%w: storefront CrashLoopBackOff: back-off restarting failed container", k8s.ErrAppRollout)

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	deploy := deploys.getByID(returned.ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", deploy.Status)
	}
	if deploy.FailureReason != deployFailureSentences[domain.FailureCrashing] {
		t.Errorf("failure reason should name it: %q", deploy.FailureReason)
	}
}

func TestDeployApp_Timeout(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	namespace := testDeployNamespace
	kube.AppRolloutErr[rolloutKey(app, namespace)] = fmt.Errorf("%w: storefront did not become ready within 5m0s", k8s.ErrAppRollout)

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	deploy := deploys.getByID(returned.ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", deploy.Status)
	}
	if !strings.Contains(deploy.FailureReason, "did not become ready") {
		t.Errorf("failure reason should name the timeout: %q", deploy.FailureReason)
	}
}

func TestDeployApp_EnvValuesNeverStoredInSnapshot(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, _ := newDeployTestService(t, app)

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if len(deploy.Spec.Env) != 1 || deploy.Spec.Env[0].Name != "API_KEY" || deploy.Spec.Env[0].Kind != apphost.KindLiteral {
		t.Fatalf("env: got %+v", deploy.Spec.Env)
	}
	blob, err := json.Marshal(deploy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(blob), "sk_live_should_never_be_stored") {
		t.Fatal("the deploy record must never carry an env variable's value")
	}

	stored, err := deployStore.GetLatest(app.ProjectID, app.ID)
	if err != nil || stored == nil {
		t.Fatalf("get latest: %v %v", stored, err)
	}
	storedBlob, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal stored: %v", err)
	}
	if strings.Contains(string(storedBlob), "sk_live_should_never_be_stored") {
		t.Fatal("the stored deploy record must never carry an env variable's value")
	}
}

func TestDeployApp_SupersedesEarlierPendingOrRolling(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() } // both rollout waits run off this goroutine

	var calls int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondReturned := make(chan struct{})
	kube.AppRolloutFunc = func(ctx context.Context, ns, name, deployID string, timeout time.Duration) error {
		if atomic.AddInt32(&calls, 1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return nil
		}
		defer close(secondReturned)
		return nil
	}

	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("first DeployApp: %v", err)
	}
	if first.Status != apphost.DeployStatusRolling {
		t.Fatalf("first deploy status: got %q want rolling", first.Status)
	}
	<-firstStarted

	second, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-2")
	if err != nil {
		t.Fatalf("second DeployApp: %v", err)
	}
	if second.Revision != first.Revision+1 {
		t.Errorf("revision: got %d want %d", second.Revision, first.Revision+1)
	}

	supersededFirst := deployStore.getByID(first.ID)
	if supersededFirst == nil || supersededFirst.Status != apphost.DeployStatusSuperseded {
		t.Fatalf("first deploy after second was created: got %+v", supersededFirst)
	}

	close(releaseFirst)
	<-secondReturned
	waitForDeployStatus(t, deployStore, second.ID, apphost.DeployStatusSucceeded)

	stillSuperseded := deployStore.getByID(first.ID)
	if stillSuperseded == nil || stillSuperseded.Status != apphost.DeployStatusSuperseded {
		t.Fatalf("first deploy after its late rollout finished: got %+v, want it to stay superseded", stillSuperseded)
	}
}

func TestDeployApp_AppNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)

	_, err := svc.DeployApp(context.Background(), app.ProjectID, "does-not-exist", "dev-1")
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("expected ErrAppNotFound, got %v", err)
	}
}

func TestListDeploys_CrossProjectIsNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("DeployApp: %v", err)
	}

	_, err := svc.ListDeploys("some-other-project", app.ID, 0)
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("expected ErrAppNotFound for a cross-project app id, got %v", err)
	}

	deploys, err := svc.ListDeploys(app.ProjectID, app.ID, 0)
	if err != nil {
		t.Fatalf("ListDeploys: %v", err)
	}
	if len(deploys) != 1 {
		t.Fatalf("expected 1 deploy, got %d", len(deploys))
	}
}

func TestNewAppDeployService_Defaults(t *testing.T) {
	app := sampleDeployApp()
	appStore := newFakeAppStoreForDeploy(app)
	deployStore := newFakeDeployStore()
	kube := k8s.NewMockClient()
	instances := fakestore.NewInstances()

	svc := NewAppDeployService(appStore, deployStore, kube, instances, nil, k8s.AppRenderOptions{TmpPercent: 25, RuntimeClass: "gvisor"})
	svc.SetImageResolver(&stubResolver{digest: resolvedDigest})

	if svc.timeout != defaultAppRolloutTimeout {
		t.Errorf("timeout: got %s want %s", svc.timeout, defaultAppRolloutTimeout)
	}
	if svc.active == nil {
		t.Error("active map must be initialized")
	}
	if svc.async == nil {
		t.Fatal("async must be initialized")
	}
	done := make(chan struct{})
	svc.async(func() { close(done) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the default async runner did not run the function in a goroutine")
	}
}

func TestDeployApp_AppLookupError(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	svc.apps.(*fakeAppStoreForDeploy).getErr = errors.New("db down")

	_, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "look up app") {
		t.Fatalf("expected a wrapped lookup error, got %v", err)
	}
}

func TestDeployApp_InvalidTier(t *testing.T) {
	app := sampleDeployApp()
	app.Tier = "not-a-real-tier"
	svc, _, _ := newDeployTestService(t, app)

	_, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if !errors.Is(err, ErrOrgTierUnresolved) || !strings.Contains(detailOf(err), "unknown app tier") {
		t.Fatalf("expected an unresolved plan, got %v", err)
	}
}

func TestDeployApp_CreateError(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, _ := newDeployTestService(t, app)
	deployStore.createErr = errors.New("db down")

	_, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("expected the store's error, got %v", err)
	}
}

func TestDeployApp_NamespaceMissingMarksDeployFailed(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	instances := fakestore.NewInstances() // holds no instance for app.ProjectID
	svc.instances = instances

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", deploy.Status)
	}
	if !strings.Contains(deploy.FailureReason, "namespace") {
		t.Errorf("failure reason should name it: %q", deploy.FailureReason)
	}
}

func TestDeployApp_ApplyWorkloadErrorMarksDeployFailed(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	kube.ApplyAppWorkloadErr = errors.New("apply refused")

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", deploy.Status)
	}
	if !strings.Contains(deploy.FailureReason, "contact support (ref ") {
		t.Errorf("failure reason should name it: %q", deploy.FailureReason)
	}
}

func TestListDeploys_AppLookupError(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	svc.apps.(*fakeAppStoreForDeploy).getErr = errors.New("db down")

	_, err := svc.ListDeploys(app.ProjectID, app.ID, 0)
	if err == nil || !strings.Contains(err.Error(), "look up app") {
		t.Fatalf("expected a wrapped lookup error, got %v", err)
	}
}

func TestListDeploys_StoreError(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, _ := newDeployTestService(t, app)
	deployStore.listErr = errors.New("db down")

	_, err := svc.ListDeploys(app.ProjectID, app.ID, 0)
	if err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("expected the store's error, got %v", err)
	}
}

func TestNamespaceFor_InstanceLookupError(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	instances := fakestore.NewInstances()
	instances.Err = errors.New("db down")
	svc.instances = instances

	_, err := svc.namespaceFor(app.ProjectID)
	if err == nil || !strings.Contains(err.Error(), "look up project namespace") {
		t.Fatalf("expected a wrapped lookup error, got %v", err)
	}
}

func TestNamespaceFor_NoInstanceIsAnError(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	svc.instances = fakestore.NewInstances()

	_, err := svc.namespaceFor(app.ProjectID)
	if err == nil {
		t.Fatal("expected an error for a project with no instance")
	}
}

func TestRedeployApp_UsesFrozenConfigNotCurrentApp(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)

	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	frozenImage := first.Image
	if want := apphost.PinImage(app.Image, resolvedDigest); frozenImage != want {
		t.Fatalf("first deploy image: got %q want %q", frozenImage, want)
	}

	// The app record changes after the deploy; a redeploy must ignore this.
	appStore := svc.apps.(*fakeAppStoreForDeploy)
	appStore.mu.Lock()
	appStore.apps[app.ProjectID+"/"+app.ID].Image = "ghcr.io/acme/storefront:9.9.9"
	appStore.apps[app.ProjectID+"/"+app.ID].Env = nil
	appStore.mu.Unlock()

	redeploy, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, first.ID, "dev-2")
	if err != nil {
		t.Fatalf("RedeployApp: %v", err)
	}
	if redeploy.Image != frozenImage {
		t.Errorf("redeploy image: got %q want the frozen %q, not the app's new image", redeploy.Image, frozenImage)
	}
	if len(redeploy.Spec.Env) != 1 || redeploy.Spec.Env[0].Name != "API_KEY" {
		t.Errorf("redeploy env: got %+v, want the frozen env", redeploy.Spec.Env)
	}
	if redeploy.RedeployOf != first.ID {
		t.Errorf("redeployOf: got %q want %q", redeploy.RedeployOf, first.ID)
	}
	if redeploy.Revision != first.Revision+1 {
		t.Errorf("revision: got %d want %d", redeploy.Revision, first.Revision+1)
	}

	// The app record itself must stay untouched by the redeploy.
	current, err := appStore.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatalf("get app: %v", err)
	}
	if current.Image != "ghcr.io/acme/storefront:9.9.9" {
		t.Fatalf("RedeployApp must not write back to the app record: got %q", current.Image)
	}
}

func TestRedeployApp_UnknownDeployIsNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)

	_, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, "does-not-exist", "dev-1")
	if !errors.Is(err, apphost.ErrDeployNotFound) {
		t.Fatalf("expected ErrDeployNotFound, got %v", err)
	}
}

func TestRedeployApp_CrossAppDeployIsNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	otherApp := sampleDeployApp()
	otherApp.ID = "other-app"
	appStore := svc.apps.(*fakeAppStoreForDeploy)
	appStore.mu.Lock()
	appStore.apps[otherApp.ProjectID+"/"+otherApp.ID] = otherApp
	appStore.mu.Unlock()

	_, err = svc.RedeployApp(context.Background(), app.ProjectID, otherApp.ID, deploy.ID, "dev-1")
	if !errors.Is(err, apphost.ErrDeployNotFound) {
		t.Fatalf("expected ErrDeployNotFound for a deploy of a different app, got %v", err)
	}
}

func TestRedeployApp_CrossProjectDeployIsNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}

	_, err = svc.RedeployApp(context.Background(), "some-other-project", app.ID, deploy.ID, "dev-1")
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("expected ErrAppNotFound for a project that holds no such app, got %v", err)
	}
}

func TestRedeployApp_AppNotFound(t *testing.T) {
	app := sampleDeployApp()
	svc, _, _ := newDeployTestService(t, app)

	_, err := svc.RedeployApp(context.Background(), app.ProjectID, "does-not-exist", "dep-1", "dev-1")
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("expected ErrAppNotFound, got %v", err)
	}
}

func TestRedeployApp_DeployLookupError(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, _ := newDeployTestService(t, app)
	deployStore.getErr = errors.New("db down")

	_, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, "dep-1", "dev-1")
	if err == nil || !strings.Contains(err.Error(), "look up deploy") {
		t.Fatalf("expected a wrapped lookup error, got %v", err)
	}
}

func TestRedeployApp_SupersedesARollingDeploy(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, kube := newDeployTestService(t, app)
	svc.async = func(f func()) { go f() }

	var calls int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	kube.AppRolloutFunc = func(ctx context.Context, ns, name, deployID string, timeout time.Duration) error {
		if atomic.AddInt32(&calls, 1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return nil
		}
		return nil
	}

	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("first DeployApp: %v", err)
	}
	<-firstStarted

	redeploy, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, first.ID, "dev-2")
	if err != nil {
		t.Fatalf("RedeployApp: %v", err)
	}
	close(releaseFirst)
	waitForDeployStatus(t, deployStore, redeploy.ID, apphost.DeployStatusSucceeded)

	stillSuperseded := deployStore.getByID(first.ID)
	if stillSuperseded == nil || stillSuperseded.Status != apphost.DeployStatusSuperseded {
		t.Fatalf("first deploy after being redeployed: got %+v, want it to stay superseded", stillSuperseded)
	}
}

func TestRedeployApp_FailedApplyMarksDeployFailed(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	source, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	kube.ApplyAppWorkloadErr = errors.New("apply refused")

	redeploy, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, source.ID, "dev-2")
	if err != nil {
		t.Fatalf("RedeployApp: %v", err)
	}
	if redeploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status: got %q want failed", redeploy.Status)
	}
	if !strings.Contains(redeploy.FailureReason, "contact support (ref ") {
		t.Errorf("failure reason should name it: %q", redeploy.FailureReason)
	}
}

func TestSetStatus_LogsStoreErrorWithoutPanicking(t *testing.T) {
	app := sampleDeployApp()
	svc, deployStore, _ := newDeployTestService(t, app)
	deployStore.updateErr = errors.New("db down")

	deploy := &apphost.Deploy{ID: "dep-1"}
	svc.setStatus(deploy, apphost.DeployStatusSucceeded, "", nil)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Errorf("in-memory status: got %q", deploy.Status)
	}
}

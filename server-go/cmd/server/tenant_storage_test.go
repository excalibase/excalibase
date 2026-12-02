package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func sizedConfig() config.AppConfig {
	return config.AppConfig{
		ProvisionerMode: "k8s", TenantStorageClass: "excalibase-tenant", TenantStorageRequireSized: true,
		TenantSizedProvisioners: []string{"local.csi.openebs.io"}, StorageBudgetPercent: 80,
		StorageLVMNamespace: "openebs", StorageLVMVolumeGroup: "excalibase-tenants",
	}
}

func TestBuildStorageBudget(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.VolumeGroupBytes = 100 << 30
	budget, err := buildStorageBudget(sizedConfig(), kube)
	if err != nil || budget == nil {
		t.Fatalf("budget %v, %v", budget, err)
	}
	report, err := budget.Report(context.Background())
	if err != nil || report.BudgetBytes != 80<<30 {
		t.Fatalf("report %+v, %v", report, err)
	}
	fixed := config.AppConfig{StorageBudgetPercent: 80, StorageNodeCapacity: "10Gi"}
	budget, _ = buildStorageBudget(fixed, kube)
	if report, _ := budget.Report(context.Background()); report.CapacityBytes != 10<<30 {
		t.Fatalf("fixed capacity report %+v", report)
	}
	if budget, err := buildStorageBudget(config.AppConfig{}, kube); budget != nil || err != nil {
		t.Fatalf("no capacity configured: %v %v, want no budget", budget, err)
	}
}

// Production refuses to start without sized tenant storage and a readable budget.
func TestVerifyTenantStorage(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.VolumeGroupBytes = 100 << 30
	budget, _ := buildStorageBudget(sizedConfig(), kube)
	if err := verifyTenantStorage(context.Background(), sizedConfig(), kube, budget); err != nil {
		t.Fatalf("sized storage refused: %v", err)
	}
	kube.SizedClassErr = k8s.ErrStorageNotSized
	if err := verifyTenantStorage(context.Background(), sizedConfig(), kube, budget); !errors.Is(err, k8s.ErrStorageNotSized) {
		t.Fatalf("err = %v, want ErrStorageNotSized", err)
	}
	kube.SizedClassErr, kube.VolumeGroupBytes = nil, 0
	if err := verifyTenantStorage(context.Background(), sizedConfig(), kube, budget); err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("err = %v, want the unreadable capacity refused", err)
	}
	if err := verifyTenantStorage(context.Background(), sizedConfig(), nil, budget); err == nil {
		t.Fatal("no Kubernetes client must be refused in production")
	}
	if err := verifyTenantStorage(context.Background(), config.AppConfig{}, nil, nil); err != nil {
		t.Fatalf("a test install needs nothing: %v", err)
	}
}

// Prod runs with sized volumes required. The boot check must not read what every
// project namespace holds: a namespace that cannot be read (not bound yet, or
// terminating) would then stop the server from starting, and the pod would
// crash-loop (EXC-879).
func TestVerifyTenantStorage_DoesNotReadEveryProjectNamespace(t *testing.T) {
	expand := true
	clientset := fake.NewSimpleClientset(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "excalibase-tenant"}, Provisioner: "local.csi.openebs.io", AllowVolumeExpansion: &expand},
		bootProjectNamespace("org-ok", false), bootProjectNamespace("org-bad", false), bootProjectNamespace("org-gone", true),
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{k8s.CNPGClusterGVR: "ClusterList"})
	var listed []string
	dyn.PrependReactor("list", "clusters", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listed = append(listed, action.GetNamespace())
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "clusters"}, "", errors.New("not bound yet"))
	})
	cfg := sizedConfig()
	cfg.StorageLVMVolumeGroup, cfg.StorageNodeCapacity = "", "10Gi"
	kube := k8s.NewClientFromInterfaces(clientset, dyn)
	budget, err := buildStorageBudget(cfg, kube)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTenantStorage(context.Background(), cfg, kube, budget); err != nil {
		t.Fatalf("boot refused over a namespace it did not need: %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("boot read the clusters in %v", listed)
	}
}

func bootProjectNamespace(name string, terminating bool) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"excalibase.io/type": "project"}}}
	if terminating {
		now := metav1.Now()
		ns.DeletionTimestamp = &now
		ns.Finalizers = []string{"kubernetes"}
	}
	return ns
}

// EXC-844: an app-disk class that is not noexec would leave every new disk executable without a word,
// so a start that names one verifies it, sized storage required or not.
func TestVerifyTenantStorageRequiresTheAppDiskClassToBeNoexec(t *testing.T) {
	cfg := config.AppConfig{ProvisionerMode: "k8s", TenantStorageClass: "excalibase-tenant", AppDiskStorageClass: "excalibase-tenant-noexec"}
	kube := k8s.NewMockClient()
	if err := verifyTenantStorage(context.Background(), cfg, kube, nil); err != nil {
		t.Fatalf("a noexec class refused: %v", err)
	}
	if !slices.Contains(kube.Calls, "RequireNoexecStorageClass:excalibase-tenant-noexec") {
		t.Errorf("the app-disk class was not the one checked: %v", kube.Calls)
	}
	kube.NoexecClassErr = k8s.ErrStorageNotNoexec
	if err := verifyTenantStorage(context.Background(), cfg, kube, nil); !errors.Is(err, k8s.ErrStorageNotNoexec) {
		t.Fatalf("err = %v, want ErrStorageNotNoexec", err)
	}
	if err := verifyTenantStorage(context.Background(), cfg, nil, nil); err == nil {
		t.Fatal("no Kubernetes client must be refused when an app-disk class is named")
	}
	kube.NoexecClassErr = k8s.ErrStorageNotNoexec
	if err := verifyTenantStorage(context.Background(), config.AppConfig{ProvisionerMode: "k8s"}, kube, nil); err != nil {
		t.Fatalf("no app-disk class named, nothing to check: %v", err)
	}
}

func TestAppRenderOptionsPutAppDisksOnTheAppDiskClass(t *testing.T) {
	cfg := config.AppConfig{ProvisionerMode: "k8s", TenantStorageClass: "excalibase-tenant"}
	if got := appRenderOptions(cfg).DiskStorageClass; got != "excalibase-tenant" {
		t.Errorf("unset: %q", got)
	}
	cfg.AppDiskStorageClass = "excalibase-tenant-noexec"
	if got := appRenderOptions(cfg).DiskStorageClass; got != "excalibase-tenant-noexec" {
		t.Errorf("set: %q", got)
	}
}

func TestVerifyTenantStorageChecksTheAppDiskClassIsSizedToo(t *testing.T) {
	cfg := sizedConfig()
	cfg.AppDiskStorageClass = "excalibase-tenant-noexec"
	kube := k8s.NewMockClient()
	kube.VolumeGroupBytes = 100 << 30
	budget, _ := buildStorageBudget(cfg, kube)
	if err := verifyTenantStorage(context.Background(), cfg, kube, budget); err != nil {
		t.Fatal(err)
	}
	for _, class := range []string{"excalibase-tenant-noexec", "excalibase-tenant"} {
		if !slices.Contains(kube.Calls, "RequireSizedStorageClass:"+class) {
			t.Errorf("%s was not checked for a size limit: %v", class, kube.Calls)
		}
	}
}

// Mount options reach a gVisor sandbox only through a per-pod annotation, so a class's noexec is not known to
// hold there. Naming a class under gVisor is refused unless the operator says they verified it.
func TestAnAppDiskClassUnderGVisorNeedsTheOperatorsWord(t *testing.T) {
	for _, runtimeClass := range []string{"gvisor", "gvisor-ptrace", "runsc", "GVisor"} {
		cfg := config.AppConfig{ProvisionerMode: "k8s", AppDiskStorageClass: "excalibase-tenant-noexec", AppRuntimeClass: runtimeClass}
		if err := verifyTenantStorage(context.Background(), cfg, k8s.NewMockClient(), nil); err == nil {
			t.Errorf("%s: an app-disk class was accepted under gVisor with nobody saying it was verified", runtimeClass)
		}
		cfg.AppDiskGVisorVerified = true
		if err := verifyTenantStorage(context.Background(), cfg, k8s.NewMockClient(), nil); err != nil {
			t.Errorf("%s: refused although verified: %v", runtimeClass, err)
		}
	}
	plain := config.AppConfig{ProvisionerMode: "k8s", AppDiskStorageClass: "excalibase-tenant-noexec", AppRuntimeClass: "kata"}
	if err := verifyTenantStorage(context.Background(), plain, k8s.NewMockClient(), nil); err != nil {
		t.Errorf("another runtime class was refused: %v", err)
	}
}

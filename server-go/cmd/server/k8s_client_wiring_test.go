package main

import (
	"context"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// bastionPolicyMade reports whether a project namespace made by the configured client gets the bastion's allow.
func bastionPolicyMade(t *testing.T, cfg config.AppConfig) bool {
	t.Helper()
	clientset := fake.NewSimpleClientset()
	clientset.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = true
		return true, review, nil
	})
	client := configureK8sClient(k8s.NewClientFromInterfaces(clientset, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())), cfg)
	ctx := context.Background()
	if err := client.CreateProjectNamespace(ctx, "org1-proj", "org1"); err != nil {
		t.Fatal(err)
	}
	_, err := clientset.NetworkingV1().NetworkPolicies("org1-proj").Get(ctx, "database-postgres-from-ssh-bastion", metav1.GetOptions{})
	return err == nil
}

func TestConfigureK8sClient_FencesForTheBastionOnlyWithTheFlag(t *testing.T) {
	base := config.AppConfig{ProvisionerMode: "k8s", ProjectNamespaceRole: "excalibase-provisioning-project",
		ProvisioningServiceAccount: "provisioning-sa", PodNamespace: "excalibase-platform"}
	if bastionPolicyMade(t, base) {
		t.Error("sshbastion off: no bastion policy may be made")
	}
	on := base
	on.DarkFeatures = []features.Feature{features.SSHBastion}
	if !bastionPolicyMade(t, on) {
		t.Error("sshbastion on: project namespaces must admit the bastion")
	}
}

func TestConfigureK8sClient_CarriesTheNodeFailureToleration(t *testing.T) {
	base := k8s.NewClientFromInterfaces(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()))
	if got := configureK8sClient(base, config.AppConfig{NodeFailureTolerationSeconds: 30}).NodeFailureTolerationSeconds(); got != 30 {
		t.Errorf("the client tolerates a dead node for %d s, want 30", got)
	}
}

// Per-server volume room is read only where the platform's storage is LVM (EXC-1056).
func TestNodeVolumeRoomNamespace(t *testing.T) {
	if got := nodeVolumeRoomNamespace(config.AppConfig{StorageLVMNamespace: "openebs", StorageLVMVolumeGroup: "tenants"}); got != "openebs" {
		t.Errorf("an LVM install reads the driver's namespace, got %q", got)
	}
	if got := nodeVolumeRoomNamespace(config.AppConfig{StorageLVMNamespace: "openebs"}); got != "" {
		t.Errorf("an install with no LVM volume group checks nothing per server, got %q", got)
	}
}

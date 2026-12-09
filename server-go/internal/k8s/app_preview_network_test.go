package k8s

import (
	"context"
	"errors"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const previewTestName = "pv-aaaaaaaaaaaaaaaaaaaaaaaaaa"

// previewApp is a preview of fullApp; it even carries a database reference, which no preview built by the
// platform has, to show the fence does not depend on that.
func previewApp() *apphost.App {
	app := fullApp()
	app.ID, app.Name, app.PreviewOf = apphost.PreviewAppID("abc"), previewTestName, "app-01H"
	app.Tier, app.Replicas = domain.Free, 1
	for i := range app.Env {
		if app.Env[i].Kind == apphost.KindSecret {
			app.Env[i].Secret = ownSecret(app, app.Env[i].Name)
		}
	}
	return app
}

var wantNotAPreview = metav1.LabelSelectorRequirement{Key: previewLabelKey, Operator: metav1.LabelSelectorOpDoesNotExist}

func TestPreviewWorkload_CarriesThePreviewLabelOnItsPodsAndAnOrdinaryAppDoesNot(t *testing.T) {
	preview := mustRender(t, previewApp(), newResolver())
	if preview.Deployment.Spec.Template.Labels[previewLabelKey] != "true" || preview.Deployment.Labels[previewLabelKey] != "true" {
		t.Fatalf("labels %v / %v", preview.Deployment.Labels, preview.Deployment.Spec.Template.Labels)
	}
	if _, selects := preview.Deployment.Spec.Selector.MatchLabels[previewLabelKey]; selects {
		t.Fatal("the label is in the immutable selector")
	}
	ordinary := mustRender(t, fullApp(), newResolver())
	if _, has := ordinary.Deployment.Spec.Template.Labels[previewLabelKey]; has {
		t.Fatal("an ordinary app carries the preview label")
	}
	if ordinary.FencePolicy != nil || preview.FencePolicy == nil {
		t.Fatalf("fence policy: ordinary %v, preview %v", ordinary.FencePolicy, preview.FencePolicy)
	}
}

func TestPrivateNetworkPolicy_LeavesEveryPreviewOutOnBothSides(t *testing.T) {
	policy, err := buildAppPrivateNetworkPolicy(testNamespace)
	if err != nil {
		t.Fatal(err)
	}
	spec := privateNetworkSpec(t, policy)
	if !reflect.DeepEqual(spec.EndpointSelector.MatchExpressions, []metav1.LabelSelectorRequirement{wantNotAPreview}) {
		t.Errorf("a preview pod is selected by the project's app network: %+v", spec.EndpointSelector)
	}
	if len(spec.Ingress) != 1 || len(spec.Ingress[0].FromEndpoints) != 1 ||
		!reflect.DeepEqual(spec.Ingress[0].FromEndpoints[0].MatchExpressions, []metav1.LabelSelectorRequirement{wantNotAPreview}) {
		t.Errorf("a preview may reach the apps' ports: %+v", spec.Ingress)
	}
	if len(spec.Egress) != 1 || !reflect.DeepEqual(spec.Egress[0].ToEndpoints[0].MatchExpressions, []metav1.LabelSelectorRequirement{wantNotAPreview}) {
		t.Errorf("an app may reach a preview: %+v", spec.Egress)
	}
}

func TestPreviewEgress_HasNoDatabaseRuleAndDeniesEveryPodOfTheProject(t *testing.T) {
	spec := egressSpec(t, mustRender(t, previewApp(), newResolver()))
	for _, rule := range spec.Egress {
		for _, selector := range rule.ToEndpoints {
			if selector.MatchLabels["k8s:io.kubernetes.pod.namespace"] != "kube-system" {
				t.Errorf("a preview may reach pods outside kube-dns: %+v", rule)
			}
		}
	}
	denied := false
	for _, rule := range spec.EgressDeny {
		for _, selector := range rule.ToEndpoints {
			denied = denied || selector.MatchLabels[podNamespaceKey] == testNamespace
		}
	}
	if !denied {
		t.Fatalf("no deny of the project's own pods: %+v", spec.EgressDeny)
	}
	assertDenyRules(t, spec.EgressDeny[:2], wantDeniedRanges)
}

func TestPreviewEgress_AnOrdinaryAppKeepsItsDatabaseRulesAndHasNoNamespaceDeny(t *testing.T) {
	spec := egressSpec(t, mustRender(t, fullApp(), newResolver()))
	if len(spec.Egress) != 4 {
		t.Fatalf("an app with a database reference lost its rules: %d", len(spec.Egress))
	}
	for _, rule := range spec.EgressDeny {
		if len(rule.ToEndpoints) != 0 {
			t.Fatalf("an ordinary app got a deny of its own project's pods: %+v", rule)
		}
	}
}

func TestPreviewsFencePolicy_DeniesPreviewPodsIntoEveryOtherPodOfTheNamespace(t *testing.T) {
	policy, err := buildAppPreviewsFencePolicy(testNamespace)
	if err != nil {
		t.Fatal(err)
	}
	if policy.GetName() != AppPreviewsFencePolicyName || policy.GetNamespace() != testNamespace {
		t.Fatalf("policy %s/%s", policy.GetNamespace(), policy.GetName())
	}
	if _, ok := policy.GetLabels()["excalibase.io/app"]; ok {
		t.Error("the fence carries an app's id: deleting that app would take the namespace's fence with it")
	}
	spec := privateNetworkSpec(t, policy)
	if !reflect.DeepEqual(spec.EndpointSelector.MatchExpressions, []metav1.LabelSelectorRequirement{wantNotAPreview}) || len(spec.EndpointSelector.MatchLabels) != 0 {
		t.Errorf("selector %+v: the fence protects every pod that is not a preview", spec.EndpointSelector)
	}
	peer := metav1.LabelSelector{
		MatchLabels:      map[string]string{previewLabelKey: "true", podNamespaceKey: testNamespace},
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: previewDatabaseLabelKey, Operator: metav1.LabelSelectorOpDoesNotExist}},
	}
	if len(spec.IngressDeny) != 1 || !reflect.DeepEqual(spec.IngressDeny[0].FromEndpoints, []metav1.LabelSelector{peer}) || len(spec.Ingress) != 0 {
		t.Errorf("ingress deny %+v, allow %+v", spec.IngressDeny, spec.Ingress)
	}
	if _, err := buildAppPreviewsFencePolicy("not a namespace"); err == nil {
		t.Error("a fence was built for something that is no project namespace")
	}
}

func TestApplyAppWorkload_APreviewGetsItsFenceAndAnOrdinaryAppDoesNot(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.ApplyAppWorkload(ctx, testNamespace, mustRender(t, previewApp(), newResolver())); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetCRD(ctx, CiliumNetworkPolicyGVR, testNamespace, AppPreviewsFencePolicyName); err != nil {
		t.Fatalf("the fence is not there: %v", err)
	}
	other := newFakeClient()
	if err := other.ApplyAppWorkload(ctx, testNamespace, mustRender(t, fullApp(), newResolver())); err != nil {
		t.Fatal(err)
	}
	if _, err := other.GetCRD(ctx, CiliumNetworkPolicyGVR, testNamespace, AppPreviewsFencePolicyName); err == nil {
		t.Fatal("an ordinary app made a preview fence")
	}
}

func TestApplyAppWorkload_APreviewIsNotDeployedWhenItsFenceCannotBeApplied(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	c.dynamicClient.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "ciliumnetworkpolicies", func(action ktesting.Action) (bool, runtime.Object, error) {
		if create, ok := action.(ktesting.CreateAction); ok {
			if obj, ok := create.GetObject().(interface{ GetName() string }); ok && obj.GetName() == AppPreviewsFencePolicyName {
				return true, nil, errors.New("no such kind")
			}
		}
		return false, nil, nil
	})
	if err := c.ApplyAppWorkload(ctx, testNamespace, mustRender(t, previewApp(), newResolver())); err == nil {
		t.Fatal("the preview was deployed unfenced")
	}
	deployments, _ := c.clientset.AppsV1().Deployments(testNamespace).List(ctx, metav1.ListOptions{})
	if len(deployments.Items) != 0 {
		t.Fatalf("a Deployment exists although its fence failed: %d", len(deployments.Items))
	}
}

func TestAppPreviewsFenceGolden(t *testing.T) {
	policy, err := buildAppPreviewsFencePolicy("org1-proj")
	if err != nil {
		t.Fatal(err)
	}
	assertGoldenAt(t, "testdata/namespace_policies/app-previews-fence.yaml", unstructuredYAML(t, policy))
}

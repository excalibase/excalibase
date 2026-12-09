package k8s

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// AppPreviewsFencePolicyName is the namespace's fence against its previews (EXC-660 phase 5).
const AppPreviewsFencePolicyName = "app-previews-fence"

const appPreviewsFenceComponent = "app-previews-fence"

const managedByLabelKey = "app.kubernetes.io/managed-by"

// notAPreview selects the pods that are not a pull request's preview.
func notAPreview() metav1.LabelSelectorRequirement {
	return metav1.LabelSelectorRequirement{Key: previewLabelKey, Operator: metav1.LabelSelectorOpDoesNotExist}
}

// previewProjectDenyRule denies a preview every pod of its project's namespace. A deny beats every allow, so
// no later rule (a database reference, the project's app network) can open the project to it.
func previewProjectDenyRule(namespace string) ciliumEgressRule {
	return ciliumEgressRule{ToEndpoints: []metav1.LabelSelector{{MatchLabels: map[string]string{podNamespaceKey: namespace}}}}
}

// previewProjectDenyFor is the namespace deny of one preview: all of it, or all but the database for a preview that
// may read it.
func previewProjectDenyFor(namespace string, app *apphost.App) ciliumEgressRule {
	if app.PreviewDatabase {
		return previewProjectDenyExceptDatabaseRule(namespace)
	}
	return previewProjectDenyRule(namespace)
}

// previewProjectDenyExceptDatabaseRule denies a preview that may read the database every pod of its project's
// namespace but the database's own: a pod without the instance role, which a NotIn matches too.
func previewProjectDenyExceptDatabaseRule(namespace string) ciliumEgressRule {
	return ciliumEgressRule{ToEndpoints: []metav1.LabelSelector{{
		MatchLabels:      map[string]string{podNamespaceKey: namespace},
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: cnpgPodRoleKey, Operator: metav1.LabelSelectorOpNotIn, Values: []string{cnpgInstanceRole}}},
	}}}
}

// buildPreviewFence is the namespace's fence for a preview's deploy, and nothing for any other app.
func buildPreviewFence(namespace string, app *apphost.App) (*unstructured.Unstructured, error) {
	if app.PreviewOf == "" {
		return nil, nil
	}
	return buildAppPreviewsFencePolicy(namespace)
}

// buildAppPreviewsFencePolicy denies a preview's traffic into every pod of the namespace that is not a preview:
// the database, the apps and the platform's own pods there. It is namespace-wide (its labels carry no app), so
// deleting one preview leaves it for the next.
func buildAppPreviewsFencePolicy(namespace string) (*unstructured.Unstructured, error) {
	if err := requireProjectNamespace(namespace); err != nil {
		return nil, err
	}
	spec := ciliumPolicySpec{
		EndpointSelector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{notAPreview()}},
		// A preview that may read the database is let past here; its own egress policy denies it every other pod.
		IngressDeny: []ciliumIngressRule{{FromEndpoints: []metav1.LabelSelector{{
			MatchLabels:      map[string]string{previewLabelKey: "true", podNamespaceKey: namespace},
			MatchExpressions: []metav1.LabelSelectorRequirement{{Key: previewDatabaseLabelKey, Operator: metav1.LabelSelectorOpDoesNotExist}},
		}}}},
	}
	return newNamespacePolicy(namespace, AppPreviewsFencePolicyName, appPreviewsFenceComponent, spec)
}

// newNamespacePolicy is a static policy of the project namespace: its labels carry no app, so deleting an app
// never deletes it.
func newNamespacePolicy(namespace, name, component string, spec ciliumPolicySpec) (*unstructured.Unstructured, error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return nil, fmt.Errorf("%w: policy %s: %w", ErrRenderApp, name, err)
	}
	policy := &unstructured.Unstructured{Object: map[string]interface{}{"spec": content}}
	policy.SetAPIVersion(CiliumNetworkPolicyGVR.GroupVersion().String())
	policy.SetKind(ciliumPolicyKind)
	policy.SetName(name)
	policy.SetNamespace(namespace)
	policy.SetLabels(map[string]string{componentLabelKey: component, managedByLabelKey: appManagedByValue})
	return policy, nil
}

func requireProjectNamespace(namespace string) error {
	if !namespacePattern.MatchString(namespace) {
		return fmt.Errorf("%w: %q is not a project namespace", ErrRenderApp, namespace)
	}
	return nil
}

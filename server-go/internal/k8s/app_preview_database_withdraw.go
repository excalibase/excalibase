package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// WithdrawPreviewDatabase takes the project's database from a running preview now (EXC-660): its egress policy
// becomes the one a preview without the opt-in gets, and its Deployment loses the label the namespace fence lets
// past, which rolls its pods. A preview that is gone has nothing to withdraw.
func (c *Client) WithdrawPreviewDatabase(ctx context.Context, namespace, _, appName string) error {
	policies := c.dynamicClient.Resource(CiliumNetworkPolicyGVR).Namespace(namespace)
	policy, err := policies.Get(ctx, AppEgressPolicyName(appName), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read the preview's egress policy: %w", err)
	}
	if err == nil {
		if err := withoutPreviewDatabase(policy, namespace); err != nil {
			return err
		}
		if _, err := policies.Update(ctx, policy, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("close the preview's egress to the database: %w", err)
		}
	}
	patch, err := json.Marshal(dropDatabaseLabel)
	if err != nil {
		return err
	}
	_, err = c.clientset.AppsV1().Deployments(namespace).Patch(ctx, AppObjectName(appName), types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("take the database label from the preview: %w", err)
	}
	return nil
}

// dropDatabaseLabel is the merge patch that takes the label from the Deployment and from the pods it makes.
var dropDatabaseLabel = labelsPatch{
	Metadata: labelDrop{Labels: map[string]*string{previewDatabaseLabelKey: nil}},
	Spec:     specDrop{Template: templateDrop{Metadata: labelDrop{Labels: map[string]*string{previewDatabaseLabelKey: nil}}}},
}

type (
	labelDrop struct {
		Labels map[string]*string `json:"labels"`
	}
	templateDrop struct {
		Metadata labelDrop `json:"metadata"`
	}
	specDrop struct {
		Template templateDrop `json:"template"`
	}
	labelsPatch struct {
		Metadata labelDrop `json:"metadata"`
		Spec     specDrop  `json:"spec"`
	}
)

// withoutPreviewDatabase rewrites a preview's egress policy as it is rendered for a preview that may not read the
// database: its allow rule for the database pods goes and its deny of the namespace has no exception.
func withoutPreviewDatabase(policy *unstructured.Unstructured, namespace string) error {
	var spec ciliumPolicySpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(policy.Object["spec"].(map[string]any), &spec); err != nil {
		return fmt.Errorf("read the preview's egress policy: %w", err)
	}
	database, exception := appOwnDatabaseRule(), previewProjectDenyExceptDatabaseRule(namespace)
	allow := make([]ciliumEgressRule, 0, len(spec.Egress))
	for _, rule := range spec.Egress {
		if !reflect.DeepEqual(rule, database) {
			allow = append(allow, rule)
		}
	}
	spec.Egress = allow
	for i, rule := range spec.EgressDeny {
		if reflect.DeepEqual(rule, exception) {
			spec.EgressDeny[i] = previewProjectDenyRule(namespace)
		}
	}
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&spec)
	if err != nil {
		return fmt.Errorf("write the preview's egress policy: %w", err)
	}
	policy.Object["spec"] = content
	return nil
}

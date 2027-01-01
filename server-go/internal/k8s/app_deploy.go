package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	appRolloutPollInterval = 2 * time.Second
	crashLoopRestartLimit  = 3
	unschedulableGrace     = 30 * time.Second
)

var ErrAppRollout = fmt.Errorf("app rollout")

// ApplyAppWorkload fences the pods before they exist, so no app pod ever runs unfenced.
func (c *Client) ApplyAppWorkload(ctx context.Context, namespace string, workload *AppWorkload) error {
	if !workload.complete() {
		return fmt.Errorf("apply app workload: nothing rendered")
	}
	if err := c.applyAppFences(ctx, namespace, workload); err != nil {
		return err
	}
	if err := c.applyDeploymentWithSecrets(ctx, namespace, workload); err != nil {
		return err
	}
	return c.applyAppRoute(ctx, namespace, workload)
}

// applyDeploymentWithSecrets writes the workload's Secrets, disk and Deployment, and hands each Secret to the Deployment.
func (c *Client) applyDeploymentWithSecrets(ctx context.Context, namespace string, workload *AppWorkload) error {
	// The Secrets go before the Deployment: a pod started before they exist fails to start.
	secrets := []struct {
		name    string
		desired *corev1.Secret
	}{
		{workload.Deployment.Name + appEnvSecretSuffix, workload.EnvSecret},
		{workload.Deployment.Name + appPullSecretSuffix, workload.PullSecret},
	}
	for _, secret := range secrets {
		if secret.desired == nil {
			continue
		}
		if err := c.applyAppSecret(ctx, namespace, secret.desired); err != nil {
			return err
		}
	}
	if workload.Disk != nil {
		if err := c.ensureAppDisk(ctx, namespace, workload.Disk); err != nil {
			return err
		}
	}
	deployment, err := c.applyAppDeployment(ctx, namespace, workload.Deployment)
	if err != nil {
		return err
	}
	for _, secret := range secrets {
		if err := c.settleAppSecret(ctx, namespace, secret.name, secret.desired != nil, deployment); err != nil {
			return err
		}
	}
	return nil
}

// applyAppFences writes the app's two policies. Nothing is written until the Deployment is known to
// be this app's: the policies and Secrets carry the same name and would otherwise be overwritten
// before the Deployment refused.
func (c *Client) applyAppFences(ctx context.Context, namespace string, workload *AppWorkload) error {
	if err := c.requireDeploymentOwner(ctx, namespace, workload.Deployment); err != nil {
		return err
	}
	return c.applyAppPolicies(ctx, namespace, workload)
}

// applyAppPolicies writes the app's egress and ingress policies.
func (c *Client) applyAppPolicies(ctx context.Context, namespace string, workload *AppWorkload) error {
	if workload.FencePolicy != nil {
		if err := c.applyCiliumPolicy(ctx, namespace, workload.FencePolicy, "preview fence policy"); err != nil {
			return err
		}
	}
	if err := c.applyAppPolicy(ctx, namespace, workload.EgressPolicy, "egress"); err != nil {
		return err
	}
	return c.applyAppPolicy(ctx, namespace, workload.IngressPolicy, "ingress")
}

// applyAppRoute routes a public app; an internal service loses the route and certificate it had while public.
func (c *Client) applyAppRoute(ctx context.Context, namespace string, workload *AppWorkload) error {
	if err := c.applyAppService(ctx, namespace, workload.Service); err != nil {
		return err
	}
	if workload.Ingress != nil {
		return c.applyAppHostRoute(ctx, namespace, workload)
	}
	// The route and certificate carry the primary name whichever slot the workload runs in.
	routeName := AppObjectName(workload.Deployment.Labels[AppLabelName])
	if err := c.removeAppIngress(ctx, namespace, routeName); err != nil {
		return err
	}
	if workload.dropHostCertificate {
		return c.dropAppHostCertificate(ctx, namespace, routeName)
	}
	return nil
}

// removeAppIngress takes away the route a public app had once it is deployed as an internal service.
func (c *Client) removeAppIngress(ctx context.Context, namespace, name string) error {
	err := c.clientset.NetworkingV1().Ingresses(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("remove app ingress: %w", err)
	}
	return nil
}

func (w *AppWorkload) complete() bool {
	return w != nil && w.Deployment != nil && w.EgressPolicy != nil &&
		w.Service != nil && w.IngressPolicy != nil && (w.Ingress != nil) != w.Internal
}

func (c *Client) applyAppDeployment(ctx context.Context, namespace string, desired *appsv1.Deployment) (*appsv1.Deployment, error) {
	deployments := c.clientset.AppsV1().Deployments(namespace)
	existing, err := deployments.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return c.createAppDeployment(ctx, namespace, desired)
	}
	if err != nil {
		return nil, fmt.Errorf("read app deployment: %w", err)
	}
	if err := requireSameOwner(existing, desired); err != nil {
		return nil, err
	}
	updated := existing.DeepCopy()
	updated.Labels = desired.Labels
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	for key, value := range desired.Annotations {
		updated.Annotations[key] = value
	}
	delete(updated.Annotations, appPausedReplicasAnnotation)
	// A new version in a slot that was on standby is not on standby any more.
	delete(updated.Annotations, standbyUntilAnnotation)
	updated.Spec = desired.Spec
	applied, err := deployments.Update(ctx, updated, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("update app deployment: %w", err)
	}
	return applied, nil
}

// applyAppSecret writes the values; the owner reference it already carries
// is kept, since the Deployment it names is the same one across deploys.
func (c *Client) applyAppSecret(ctx context.Context, namespace string, desired *corev1.Secret) error {
	secrets := c.clientset.CoreV1().Secrets(namespace)
	existing, err := secrets.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := secrets.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create app secret %s: %w", desired.Name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app secret %s: %w", desired.Name, err)
	}
	if !sameAppOwner(existing.Labels, desired.Labels) {
		return fmt.Errorf("secret %s/%s belongs to something other than this app; refusing to take it over", namespace, desired.Name)
	}
	updated := existing.DeepCopy()
	updated.Labels = desired.Labels
	updated.Type = desired.Type
	updated.Data = desired.Data
	updated.StringData = nil
	if _, err := secrets.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update app secret %s: %w", desired.Name, err)
	}
	return nil
}

// settleAppSecret hands the Secret to the Deployment, so it is collected
// with the app's workload, or deletes a Secret the app no longer needs so no
// value or credential it stopped using stays readable in the cluster.
func (c *Client) settleAppSecret(ctx context.Context, namespace, name string, wanted bool, owner *appsv1.Deployment) error {
	secrets := c.clientset.CoreV1().Secrets(namespace)
	if !wanted {
		if err := secrets.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete app secret %s: %w", name, err)
		}
		return nil
	}
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read app secret %s: %w", name, err)
	}
	ownerRef := metav1.OwnerReference{
		APIVersion: appsv1.SchemeGroupVersion.String(), Kind: "Deployment",
		Name: owner.Name, UID: owner.UID,
	}
	if len(secret.OwnerReferences) == 1 && secret.OwnerReferences[0] == ownerRef {
		return nil
	}
	secret.OwnerReferences = []metav1.OwnerReference{ownerRef}
	if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("own app secret %s: %w", name, err)
	}
	return nil
}

// applyAppService keeps the cluster IP the API server assigned: it is immutable.
func (c *Client) applyAppService(ctx context.Context, namespace string, desired *corev1.Service) error {
	services := c.clientset.CoreV1().Services(namespace)
	existing, err := services.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		created := desired.DeepCopy()
		if err := keepLiveSlot(created, desired); err != nil {
			return err
		}
		if err := c.rebuildCanary(ctx, namespace, created); err != nil {
			return err
		}
		if _, err := services.Create(ctx, created, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create app service: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app service: %w", err)
	}
	if !sameAppOwner(existing.Labels, desired.Labels) {
		return fmt.Errorf("service %s/%s belongs to something other than this app; refusing to take it over", namespace, desired.Name)
	}
	updated := existing.DeepCopy()
	updated.Labels = desired.Labels
	// Only the edge limit is the platform's; any other annotation on the Service stays.
	updated.Annotations = withEdgeLimit(updated.Annotations, desired.Annotations)
	updated.Spec.Type = desired.Spec.Type
	updated.Spec.Selector = desired.Spec.Selector
	if err := keepLiveSlot(updated, desired); err != nil {
		return err
	}
	updated.Spec.Ports = desired.Spec.Ports
	if _, err := services.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update app service: %w", err)
	}
	return nil
}

// keepLiveSlot makes a switched app keep selecting the slot that serves, whatever route apply or
// restore comes through; the slot a render names wins, and a value that is no slot fails.
func keepLiveSlot(updated, desired *corev1.Service) error {
	live := desired.Annotations[liveSlotAnnotation]
	if live == "" {
		live = updated.Annotations[liveSlotAnnotation]
	}
	if live == "" {
		return nil
	}
	slot, err := parseLiveSlot(live)
	if err != nil {
		return err
	}
	updated.Spec.Selector = desired.Spec.Selector
	if desired.Annotations[liveSlotAnnotation] != "" {
		// Only a flip names the slot: it sends everything to one slot, which ends any canary.
		clearCanary(updated)
	}
	return setLiveSlot(updated, slot)
}

// withEdgeLimit sets or clears the edge limit annotation to what the render wants.
func withEdgeLimit(existing, desired map[string]string) map[string]string {
	out := maps.Clone(existing)
	// A rendered Service is a served one: the paused page, if it had one, ends here.
	delete(out, appPausedRouteAnnotation)
	if want, ok := desired[haproxyBackendSnippet]; ok {
		if out == nil {
			out = map[string]string{}
		}
		out[haproxyBackendSnippet] = want
		return out
	}
	delete(out, haproxyBackendSnippet)
	return out
}

// sameAppOwner: the Service is named after the app, so only one this app rendered may be updated.
func sameAppOwner(existing, desired map[string]string) bool {
	const appKey, managedKey = "excalibase.io/app", "app.kubernetes.io/managed-by"
	return existing[managedKey] == appManagedByValue && existing[appKey] != "" && existing[appKey] == desired[appKey]
}

func (c *Client) applyAppIngress(ctx context.Context, namespace string, desired *networkingv1.Ingress) error {
	ingresses := c.clientset.NetworkingV1().Ingresses(namespace)
	existing, err := ingresses.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := ingresses.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create app ingress: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app ingress: %w", err)
	}
	updated := existing.DeepCopy()
	updated.Labels = desired.Labels
	updated.Annotations = withRedirectAnnotationsOf(existing.Annotations, desired.Annotations)
	updated.Spec = desired.Spec
	if _, err := ingresses.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update app ingress: %w", err)
	}
	return nil
}

// A cluster without Cilium has no such kind, so the apply fails instead of leaving the app unfenced.
func (c *Client) applyAppPolicy(ctx context.Context, namespace string, desired *unstructured.Unstructured, direction string) error {
	existing, err := c.dynamicClient.Resource(CiliumNetworkPolicyGVR).Namespace(namespace).Get(ctx, desired.GetName(), metav1.GetOptions{})
	if err == nil && !sameAppOwner(existing.GetLabels(), desired.GetLabels()) {
		return fmt.Errorf("app %s policy %s/%s belongs to something other than this app; refusing to take it over", direction, namespace, desired.GetName())
	}
	return c.applyCiliumPolicy(ctx, namespace, desired, "app "+direction+" policy")
}

func (c *Client) applyCiliumPolicy(ctx context.Context, namespace string, desired *unstructured.Unstructured, what string) error {
	policies := c.dynamicClient.Resource(CiliumNetworkPolicyGVR).Namespace(namespace)
	existing, err := policies.Get(ctx, desired.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := policies.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create %s: %w", what, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", what, err)
	}
	updated := existing.DeepCopy()
	updated.SetLabels(desired.GetLabels())
	updated.Object["spec"] = runtime.DeepCopyJSONValue(desired.Object["spec"])
	if _, err := policies.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update %s: %w", what, err)
	}
	return nil
}

// These reasons fail the wait immediately instead of waiting out the full timeout.
// The pods come from settledPods, so a fetch that will be tried again is not among them.
var badImageReasons = map[string]bool{
	"ImagePullBackOff":           true,
	"ErrImagePull":               true,
	"CreateContainerConfigError": true,
	"InvalidImageName":           true,
}

// WaitForAppRollout reports success only once the Deployment carries deployID
// and has converged, so a watch resumed after a restart never mistakes the
// workload a previous deploy left running for this one.
func (c *Client) WaitForAppRollout(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error {
	return c.waitForApp(ctx, namespace, name, deployID, timeout)
}

// waitForApp waits for the Deployment to converge; an empty deployID accepts whichever deploy it carries.
func (c *Client) waitForApp(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	applied, fetchFailed := false, ""
	waitCtx = OnImageRetry(waitCtx, func(why string) { fetchFailed = why })
	err := wait.PollUntilContextCancel(waitCtx, appRolloutPollInterval, true, func(pollCtx context.Context) (bool, error) {
		dep, err := c.clientset.AppsV1().Deployments(namespace).Get(pollCtx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read app deployment: %w", err)
		}
		if deployID != "" && dep.Annotations[appDeployAnnotation] != deployID {
			return false, nil
		}
		applied = true
		return c.rolloutDone(pollCtx, namespace, name, dep)
	})
	if err == nil {
		return nil
	}
	// The client's rate limiter reports the deadline in its own words, so ask
	// the context rather than the error.
	if ctx.Err() != nil || !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return err
	}
	if !applied {
		return fmt.Errorf("%w: %s never ran this deploy's workload within %s", ErrAppRollout, name, timeout)
	}
	if fetchFailed != "" {
		return fmt.Errorf("%w: %s %s", ErrAppRollout, name, fetchFailed)
	}
	return fmt.Errorf("%w: %s did not become ready within %s", ErrAppRollout, name, timeout)
}

// AppAvailableReplicas counts the app's serving pods of any revision, so a
// failed rollout still reports the previous version's; no Deployment is zero.
func (c *Client) AppAvailableReplicas(ctx context.Context, namespace, name string) (int32, error) {
	dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read app deployment: %w", err)
	}
	return dep.Status.AvailableReplicas, nil
}

// AppReadyReplicas counts the app's pods that are ready now. Unlike AppAvailableReplicas it does not wait
// out minReadySeconds, so it is when traffic can reach the app, which is what a gap is measured in.
func (c *Client) AppReadyReplicas(ctx context.Context, namespace, name string) (int32, error) {
	dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read app deployment: %w", err)
	}
	return dep.Status.ReadyReplicas, nil
}

func (c *Client) rolloutDone(ctx context.Context, namespace, name string, dep *appsv1.Deployment) (bool, error) {
	if converged(dep) {
		return true, nil
	}
	// Until the controller has seen the new spec, the revision annotation
	// still names the previous ReplicaSet, whose pods may be failing.
	if dep.Status.ObservedGeneration < dep.Generation {
		return false, nil
	}
	if reason, message, bad := c.badPod(ctx, namespace, dep); bad {
		return false, fmt.Errorf("%w: %s %s: %s", ErrAppRollout, name, reason, message)
	}
	return false, nil
}

func converged(dep *appsv1.Deployment) bool {
	if dep.Spec.Replicas == nil {
		return false
	}
	want := *dep.Spec.Replicas
	return dep.Status.ObservedGeneration >= dep.Generation &&
		dep.Status.UpdatedReplicas == want &&
		dep.Status.Replicas == want &&
		dep.Status.AvailableReplicas == want
}

const revisionAnnotation = "deployment.kubernetes.io/revision"

// Only inspects dep's current ReplicaSet's pods — a previous one's may still
// be crashing on the way out.
func (c *Client) badPod(ctx context.Context, namespace string, dep *appsv1.Deployment) (reason, message string, bad bool) {
	if dep.Spec.Selector == nil || len(dep.Spec.Selector.MatchLabels) == 0 {
		return "", "", false
	}
	rs := c.currentReplicaSet(ctx, namespace, dep)
	if rs == nil {
		return "", "", false
	}
	selector := labels.SelectorFromSet(dep.Spec.Selector.MatchLabels).String()
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", "", false
	}
	runtimeClass := ""
	if dep.Spec.Template.Spec.RuntimeClassName != nil {
		runtimeClass = *dep.Spec.Template.Spec.RuntimeClassName
	}
	now := time.Now()
	own := slices.DeleteFunc(pods.Items, func(pod corev1.Pod) bool { return !hasOwner(pod.OwnerReferences, rs.UID) })
	for _, pod := range c.settledPods(ctx, namespace, own) {
		if reason, message, bad := podProblem(pod, runtimeClass, now); bad {
			return reason, message, true
		}
		if awaitingProbe(pod, now) {
			if reason, message, bad := probeRejection(pod, c.podEvents(ctx, namespace, pod.Name, eventUnhealthy), now); bad {
				return reason, message, true
			}
		}
	}
	return "", "", false
}

func podProblem(pod corev1.Pod, runtimeClass string, now time.Time) (reason, message string, bad bool) {
	if detail, stuck := unschedulable(pod, now); stuck {
		return corev1.PodReasonUnschedulable,
			fmt.Sprintf("no node can run runtime class %q: %s", runtimeClass, detail), true
	}
	for _, status := range pod.Status.ContainerStatuses {
		if r, ok := waitingReason(status); ok {
			return r, status.State.Waiting.Message, true
		}
	}
	return "", "", false
}

// unschedulable waits out a grace period so an ordinary scheduling delay is not a failure.
func unschedulable(pod corev1.Pod, now time.Time) (string, bool) {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled &&
			condition.Status == corev1.ConditionFalse &&
			condition.Reason == corev1.PodReasonUnschedulable &&
			now.Sub(condition.LastTransitionTime.Time) >= unschedulableGrace {
			return condition.Message, true
		}
	}
	return "", false
}

func (c *Client) currentReplicaSet(ctx context.Context, namespace string, dep *appsv1.Deployment) *appsv1.ReplicaSet {
	want := dep.Annotations[revisionAnnotation]
	if want == "" {
		return nil
	}
	list, err := c.clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	for i := range list.Items {
		rs := &list.Items[i]
		if hasOwner(rs.OwnerReferences, dep.UID) && rs.Annotations[revisionAnnotation] == want {
			return rs
		}
	}
	return nil
}

func hasOwner(refs []metav1.OwnerReference, uid types.UID) bool {
	for _, ref := range refs {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

func waitingReason(status corev1.ContainerStatus) (string, bool) {
	waiting := status.State.Waiting
	if waiting == nil {
		return "", false
	}
	if badImageReasons[waiting.Reason] ||
		(waiting.Reason == "CrashLoopBackOff" && status.RestartCount >= crashLoopRestartLimit) {
		return waiting.Reason, true
	}
	return "", false
}

// createAppDeployment creates the Deployment; one that appeared meanwhile is used only if it is this app's.
func (c *Client) createAppDeployment(ctx context.Context, namespace string, desired *appsv1.Deployment) (*appsv1.Deployment, error) {
	deployments := c.clientset.AppsV1().Deployments(namespace)
	created, err := deployments.Create(ctx, desired, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		raced, err := deployments.Get(ctx, desired.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read app deployment: %w", err)
		}
		if err := requireSameOwner(raced, desired); err != nil {
			return nil, err
		}
		return raced, nil
	}
	if err != nil {
		return nil, fmt.Errorf("create app deployment: %w", err)
	}
	return created, nil
}

// requireSameOwner refuses a Deployment that holds the name but belongs to another app.
func requireSameOwner(existing, desired *appsv1.Deployment) error {
	if !sameAppOwner(existing.Labels, desired.Labels) {
		return fmt.Errorf("deployment %s/%s belongs to something other than this app; refusing to take it over", desired.Namespace, desired.Name)
	}
	return nil
}

// requireDeploymentOwner refuses a Deployment that exists under the name but belongs to another app.
func (c *Client) requireDeploymentOwner(ctx context.Context, namespace string, desired *appsv1.Deployment) error {
	existing, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app deployment: %w", err)
	}
	return requireSameOwner(existing, desired)
}

package k8s

// An app with a disk stops its old pod before the new one can start: the volume has one writer.
// So everything that does not need the volume is done first (EXC-917): a spare pod of the new
// image runs on the node the old copy is on, to pull the image there, and goes away again.
// The spare mounts no disk, carries no variables and replaces the image's command, so no
// customer code runs in it and nothing can write.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	prepareLabel     = "excalibase.io/prepare-switch"
	managedByLabel   = "app.kubernetes.io/managed-by"
	prepareAppLabel  = "excalibase.io/app-prepare"
	preparePodPrefix = "prepare-"
	// prepareCleanup bounds the removal of the spare pod, which must not hang a deploy.
	prepareCleanup = 30 * time.Second
	// sparePodDeadline ends a spare the platform did not get to remove: the kubelet fails it after this long.
	sparePodDeadline = 5 * time.Minute
	// prepareNeverRuns is a path that exists in no image: the container is made once the image is
	// there, then fails to start, so the image is pulled and no code of it runs.
	prepareNeverRuns = "/.excalibase-prepare-never-runs"
)

// ErrPrepareSwitch means the new image could not be pulled on the node: the deploy fails before anything stops.
var ErrPrepareSwitch = errors.New("prepare the switch")

var preparePollInterval = 500 * time.Millisecond

// PrepareAppSwitch pulls the new deploy's image onto the node the app's serving pod runs on, while that
// pod still serves. It does nothing when nothing serves. A spare that cannot run for any reason other than
// the image (a full node, a slow pull) is skipped after timeout: the deploy then only loses the saving.
func (c *Client) PrepareAppSwitch(ctx context.Context, namespace, name string, workload *AppWorkload, timeout time.Duration) error {
	node, err := c.servingNode(ctx, namespace, workload)
	if err != nil || node == "" {
		return err
	}
	owner, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the app's deployment: %w", err)
	}
	pod := sparePod(namespace, workload, node, owner)
	if _, err := c.clientset.CoreV1().Pods(namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("start the spare pod for %s: %w", name, err)
	}
	defer c.removeSpare(context.WithoutCancel(ctx), namespace, pod.Name)
	return c.awaitSparePull(ctx, namespace, name, pod.Name, timeout)
}

// servingNode is the node of a ready pod the app runs now; empty when none does.
func (c *Client) servingNode(ctx context.Context, namespace string, workload *AppWorkload) (string, error) {
	selector := labels.SelectorFromSet(workload.Deployment.Spec.Selector.MatchLabels).String()
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", fmt.Errorf("list the app's pods: %w", err)
	}
	for _, pod := range pods.Items {
		if pod.Spec.NodeName != "" && pod.DeletionTimestamp == nil && servesTraffic(pod) {
			return pod.Spec.NodeName, nil
		}
	}
	return "", nil
}

func servesTraffic(pod corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// sparePod is the app's pod reduced to what pulls its image: the same runtime class, sandbox settings and
// pull credential, on the given node, with no volumes, variables, ports or probes, and no command of the image.
func sparePod(namespace string, workload *AppWorkload, node string, owner *appsv1.Deployment) *corev1.Pod {
	template := workload.Deployment.Spec.Template.DeepCopy()
	app := template.Spec.Containers[0]
	deployID := workload.Deployment.Annotations[appDeployAnnotation]
	small := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")}
	automount, links, grace, deadline := false, false, int64(0), int64(sparePodDeadline/time.Second)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: preparePodPrefix + deployID, Namespace: namespace,
			// Not the app's own label: restarts and capacity read pods by that one, and the spare is neither.
			Labels: map[string]string{managedByLabel: appManagedByValue, prepareLabel: deployID,
				prepareAppLabel: workload.Deployment.Spec.Selector.MatchLabels[AppLabelApp]},
			// The Deployment owns it, so deleting the app takes it too, and a platform that died mid-wait leaves nothing for long.
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: owner.Name, UID: owner.UID}},
		},
		Spec: corev1.PodSpec{
			NodeName: node, RestartPolicy: corev1.RestartPolicyNever, ActiveDeadlineSeconds: &deadline,
			RuntimeClassName: template.Spec.RuntimeClassName, ImagePullSecrets: template.Spec.ImagePullSecrets,
			AutomountServiceAccountToken: &automount, EnableServiceLinks: &links, TerminationGracePeriodSeconds: &grace,
			SecurityContext: template.Spec.SecurityContext,
			Containers: []corev1.Container{{
				Name: app.Name, Image: app.Image, ImagePullPolicy: app.ImagePullPolicy, SecurityContext: app.SecurityContext,
				Command:   []string{prepareNeverRuns},
				Resources: corev1.ResourceRequirements{Requests: small, Limits: small},
			}},
		},
	}
}

// awaitSparePull waits until the image is on the node. An image the registry refuses is an error; a
// spare that never gets that far is given up on quietly.
func (c *Client) awaitSparePull(ctx context.Context, namespace, name, pod string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var refused error
	err := wait.PollUntilContextCancel(waitCtx, preparePollInterval, true, func(pollCtx context.Context) (bool, error) {
		spare, err := c.clientset.CoreV1().Pods(namespace).Get(pollCtx, pod, metav1.GetOptions{})
		if err != nil {
			return false, fmt.Errorf("read the spare pod: %w", err)
		}
		done, reason := sparePulled(spare)
		if reason != "" {
			refused = fmt.Errorf("%w: %s cannot pull its image on the node: %s", ErrPrepareSwitch, name, reason)
		}
		return done || reason != "", nil
	})
	if refused != nil {
		return refused
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return err
	}
	if err != nil {
		log.Printf("prepare %s/%s: the image was not on the node within %s; the switch goes on without it", namespace, name, timeout)
	}
	return nil
}

// sparePulled says whether the image is on the node, or why it cannot be.
func sparePulled(pod *corev1.Pod) (bool, string) {
	for _, status := range pod.Status.ContainerStatuses {
		if status.ImageID != "" || status.State.Terminated != nil {
			return true, ""
		}
		if waiting := status.State.Waiting; waiting != nil && badImageReasons[waiting.Reason] && waiting.Reason != "CreateContainerConfigError" {
			return false, waiting.Reason + ": " + waiting.Message
		}
	}
	// The pod ended without its image on the node (a full node, a taint, a sandbox that cannot start): waiting
	// for it only delays the switch, so the wait ends and the switch goes on without the saving.
	return pod.Status.Phase == corev1.PodFailed, ""
}

func (c *Client) removeSpare(ctx context.Context, namespace, pod string) {
	grace := int64(0)
	err := c.clientset.CoreV1().Pods(namespace).Delete(ctx, pod, metav1.DeleteOptions{GracePeriodSeconds: &grace})
	if err != nil && !apierrors.IsNotFound(err) {
		log.Printf("prepare %s/%s: remove the spare pod: %v", namespace, pod, err)
		return
	}
	if err := c.waitForPodsGone(ctx, namespace, prepareLabel+"="+pod[len(preparePodPrefix):], prepareCleanup); err != nil {
		log.Printf("prepare %s/%s: the spare pod did not go away: %v", namespace, pod, err)
	}
}

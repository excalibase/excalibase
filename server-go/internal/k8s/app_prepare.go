package k8s

// An app with a disk stops its old pod before the new one can start: the volume has one writer.
// So everything that does not need the volume is done first (EXC-917): a Job runs a spare pod of the new
// image on the node the old copy is on, to pull the image there, and goes away again (a Job, because the
// platform may create Jobs in a project namespace but not bare pods). The spare mounts no disk, carries
// no variables and its command is a directory, which no image can execute, so the container is created
// once the image is there and never starts: no customer code runs and nothing can write.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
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
	// spareMemory is enough for a gVisor sandbox to start; 16Mi was not.
	spareMemory = "128Mi"
	// prepareCleanup bounds the removal of the spare pod, which must not hang a deploy.
	prepareCleanup = 30 * time.Second
	// sparePodDeadline ends a spare the platform did not get to remove: the kubelet fails it after this long.
	sparePodDeadline = 5 * time.Minute
	// prepareNeverRuns is the root directory: exec of a directory fails in every image and runtime, and no image
	// can put an executable there, so the image is pulled and no code of it runs.
	prepareNeverRuns = "/"
)

// ErrPrepareSwitch means the new image could not be pulled on the node: the deploy fails before anything stops.
var ErrPrepareSwitch = errors.New("prepare the switch")

// ErrAppImagePull is an app's image a single host could not pull.
var ErrAppImagePull = errors.New("the app's image could not be pulled")

// ErrUnsupportedWorkload is a workload a single host refuses to run; its words are written for the customer.
var ErrUnsupportedWorkload = errors.New("the app's workload cannot run on a single host")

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
	job, pull := spareJob(namespace, workload, node, owner)
	defer c.removeSpare(context.WithoutCancel(ctx), namespace, job, pull)
	if pull != nil {
		if _, err := c.clientset.CoreV1().Secrets(namespace).Create(ctx, pull, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("write the spare's pull secret for %s: %w", name, err)
		}
	}
	created, err := c.clientset.BatchV1().Jobs(namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("start the spare for %s: %w", name, err)
	}
	if err == nil {
		if err := c.ownSecrets(ctx, namespace, created, pull); err != nil {
			return err
		}
	}
	return c.awaitSparePull(ctx, namespace, name, deployIDOf(workload), timeout)
}

func deployIDOf(workload *AppWorkload) string {
	return workload.Deployment.Annotations[appDeployAnnotation]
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

// spareJob is the app's pod reduced to what pulls its image: the same runtime class and sandbox settings,
// on the given node, with no volumes, variables, ports or probes, and no command of the image. Its pull
// credential is a copy under the spare's own name, since this deploy's own is only written when the workload
// is applied. The Job is owned by the Deployment, so deleting the app takes it too.
func spareJob(namespace string, workload *AppWorkload, node string, owner *appsv1.Deployment) (*batchv1.Job, *corev1.Secret) {
	template := workload.Deployment.Spec.Template.DeepCopy()
	app := template.Spec.Containers[0]
	deployID := deployIDOf(workload)
	name := preparePodPrefix + deployID
	small := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse(spareMemory)}
	automount, links, grace, deadline := false, false, int64(0), int64(sparePodDeadline/time.Second)
	// Not the app's own label: restarts and capacity read pods by that one, and the spare is neither.
	podLabels := map[string]string{managedByLabel: appManagedByValue, prepareLabel: deployID,
		prepareAppLabel: workload.Deployment.Spec.Selector.MatchLabels[AppLabelApp]}
	pull := copySecret(workload.PullSecret, name+"-pull")
	pullSecrets := template.Spec.ImagePullSecrets
	if pull != nil {
		pullSecrets = []corev1.LocalObjectReference{{Name: pull.Name}}
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: podLabels,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: owner.Name, UID: owner.UID}}},
		Spec: batchv1.JobSpec{
			BackoffLimit: pointerTo[int32](0), ActiveDeadlineSeconds: &deadline, TTLSecondsAfterFinished: pointerTo[int32](diskJobTTLSeconds),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					NodeName: node, RestartPolicy: corev1.RestartPolicyNever, ActiveDeadlineSeconds: &deadline,
					RuntimeClassName: template.Spec.RuntimeClassName, ImagePullSecrets: pullSecrets,
					AutomountServiceAccountToken: &automount, EnableServiceLinks: &links, TerminationGracePeriodSeconds: &grace,
					SecurityContext: template.Spec.SecurityContext,
					Containers: []corev1.Container{{
						Name: app.Name, Image: app.Image, ImagePullPolicy: app.ImagePullPolicy, SecurityContext: app.SecurityContext,
						Command:   []string{prepareNeverRuns},
						Resources: corev1.ResourceRequirements{Requests: small, Limits: small},
					}},
				},
			},
		},
	}
	return job, pull
}

// awaitSparePull waits until the image is on the node. An image the registry refuses or that
// could not be fetched so far is an error; a spare that never gets that far is given up on quietly.
func (c *Client) awaitSparePull(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var refused error
	fetchFailed := ""
	waitCtx = OnImageRetry(waitCtx, func(why string) { fetchFailed = why })
	cannotPull := func(why string) error {
		return fmt.Errorf("%w: %s cannot pull its image on the node: %s", ErrPrepareSwitch, name, why)
	}
	err := wait.PollUntilContextCancel(waitCtx, preparePollInterval, true, func(pollCtx context.Context) (bool, error) {
		spares, err := c.clientset.CoreV1().Pods(namespace).List(pollCtx, metav1.ListOptions{LabelSelector: prepareLabel + "=" + deployID})
		if err != nil {
			// A failed read, a rate limit near the deadline included, is not a refused image: look again.
			log.Printf("prepare %s/%s: read the spare pod: %v", namespace, name, err)
			return false, nil
		}
		if len(spares.Items) == 0 {
			return false, nil // the Job has not made its pod yet
		}
		done, reason := sparePulled(&c.settledPods(pollCtx, namespace, spares.Items)[0])
		if reason != "" {
			refused = cannotPull(reason)
		}
		return done || reason != "", nil
	})
	if refused != nil {
		return refused
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && fetchFailed != "" {
		return cannotPull(fetchFailed) // going on would stop the old copy for an image that may never come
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

func (c *Client) removeSpare(ctx context.Context, namespace string, job *batchv1.Job, pull *corev1.Secret) {
	background := metav1.DeletePropagationBackground
	err := c.clientset.BatchV1().Jobs(namespace).Delete(ctx, job.Name, metav1.DeleteOptions{PropagationPolicy: &background})
	if err != nil && !apierrors.IsNotFound(err) {
		log.Printf("prepare %s/%s: remove the spare job: %v", namespace, job.Name, err)
	}
	if pull != nil {
		if err := c.clientset.CoreV1().Secrets(namespace).Delete(ctx, pull.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			log.Printf("prepare %s/%s: remove the spare's pull secret: %v", namespace, pull.Name, err)
		}
	}
	if err := c.waitForPodsGone(ctx, namespace, prepareLabel+"="+job.Labels[prepareLabel], prepareCleanup, allPods); err != nil {
		log.Printf("prepare %s/%s: the spare pod did not go away: %v", namespace, job.Name, err)
	}
}

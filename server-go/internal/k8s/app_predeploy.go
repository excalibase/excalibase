package k8s

// A pre-deploy command (EXC-907) runs once in a one-off pod of the new image,
// with the new deploy's variables, before the workload is applied: the pod is
// rendered from the same objects as the app, so it keeps the sandbox runtime,
// the read-only root, the capability set and the tier's CPU and memory limits.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	preDeployJobPrefix = "predeploy-"
	preDeployLabel     = "excalibase.io/pre-deploy"
	jobNameSelector    = "job-name="
	// preDeployOutputBytes bounds what one run's log may read from the API server.
	preDeployOutputBytes = 64 * 1024
	preDeployOutputLines = int64(apphost.MaxPreDeployOutputLines)
	// preDeployCleanup bounds the removal of a finished run, which must not hang a deploy.
	preDeployCleanup = time.Minute
)

// preDeployGrace lets the Job report its own deadline before the wait gives up.
var preDeployGrace = 30 * time.Second

// PreDeployResult is how a pre-deploy command ended. A command that failed is
// a result, not an error: the deploy stops and says why.
type PreDeployResult struct {
	ExitCode int
	TimedOut bool
	// Failure is why the command could not run at all, such as an image that cannot be pulled.
	Failure string
	// Output is the end of what the command printed.
	Output string
}

// RenderPreDeploy renders the one-off container the pre-deploy command runs in:
// the app as the deploy will run it, with the command in place of its arguments
// and without the disk, which the serving copy holds. Nothing is applied.
func RenderPreDeploy(namespace string, app *apphost.App, resolver Resolver, opts AppRenderOptions) (*AppWorkload, error) {
	if len(app.PreDeployCommand) == 0 {
		return nil, fmt.Errorf("%w: the app has no pre-deploy command", ErrRenderApp)
	}
	oneOff := *app
	oneOff.Args = slices.Clone(app.PreDeployCommand)
	oneOff.PreDeployCommand = nil
	oneOff.Disk = nil
	return RenderAppWorkload(namespace, &oneOff, resolver, opts)
}

// PreDeployJobName names the run of one deploy.
func PreDeployJobName(deployID string) string { return preDeployJobPrefix + deployID }

// neverReady keeps the one-off pod, which wears the app's labels, out of the app's Service.
func neverReady() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"/.excalibase-pre-deploy-never-ready"}}},
		PeriodSeconds: 60, FailureThreshold: 1,
	}
}

// preDeployJob makes the Job from the rendered workload, with a copy of the
// env and pull Secrets under the run's own names: the live app's Secret holds
// the values its serving copies started with, and is not touched by a deploy that may still fail.
func preDeployJob(namespace string, workload *AppWorkload, timeout time.Duration) (*batchv1.Job, *corev1.Secret, *corev1.Secret, error) {
	deployID := workload.Deployment.Annotations[appDeployAnnotation]
	name := PreDeployJobName(deployID)
	if problems := validation.IsDNS1123Label(name); len(problems) > 0 {
		return nil, nil, nil, fmt.Errorf("%w: cannot name the pre-deploy job %q: %s", ErrRenderApp, name, strings.Join(problems, "; "))
	}
	template := workload.Deployment.Spec.Template.DeepCopy()
	pod := &template.Spec
	pod.RestartPolicy = corev1.RestartPolicyNever
	enableServiceLinks := false
	pod.EnableServiceLinks = &enableServiceLinks
	container := &pod.Containers[0]
	container.Ports, container.Lifecycle, container.ReadinessProbe = nil, nil, neverReady()
	env := copySecret(workload.EnvSecret, name+"-env")
	pull := copySecret(workload.PullSecret, name+"-pull")
	if env != nil {
		for i := range container.Env {
			if ref := container.Env[i].ValueFrom; ref != nil && ref.SecretKeyRef != nil && ref.SecretKeyRef.Name == workload.EnvSecret.Name {
				container.Env[i].ValueFrom = &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: env.Name}, Key: ref.SecretKeyRef.Key}}
			}
		}
	}
	if pull != nil {
		pod.ImagePullSecrets = []corev1.LocalObjectReference{{Name: pull.Name}}
	}
	template.Labels = withLabel(template.Labels, preDeployLabel, deployID)
	delete(template.Annotations, appEnvRevisionAnnotation)
	deadline := int64(timeout / time.Second)
	ttl := diskJobTTLSeconds
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace,
			Labels: withLabel(map[string]string{"app.kubernetes.io/managed-by": appManagedByValue}, preDeployLabel, deployID)},
		Spec: batchv1.JobSpec{
			BackoffLimit: pointerTo[int32](0), ActiveDeadlineSeconds: &deadline, TTLSecondsAfterFinished: &ttl,
			Template: *template,
		},
	}
	return job, env, pull, nil
}

func withLabel(labels map[string]string, key, value string) map[string]string {
	out := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		out[k] = v
	}
	out[key] = value
	return out
}

func copySecret(source *corev1.Secret, name string) *corev1.Secret {
	if source == nil {
		return nil
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: source.Namespace, Labels: withLabel(source.Labels, preDeployLabel, "true")},
		Type:       source.Type,
		Data:       source.Data,
	}
}

// RunPreDeploy runs the command to its end or to timeout, then removes the
// Job and its Secrets whatever happened, even when ctx was cancelled.
func (c *Client) RunPreDeploy(ctx context.Context, namespace string, workload *AppWorkload, timeout time.Duration) (PreDeployResult, error) {
	if workload == nil || workload.Deployment == nil {
		return PreDeployResult{}, fmt.Errorf("%w: nothing to run", ErrRenderApp)
	}
	job, env, pull, err := preDeployJob(namespace, workload, timeout)
	if err != nil {
		return PreDeployResult{}, err
	}
	defer c.removePreDeploy(context.WithoutCancel(ctx), namespace, job, env, pull)
	for _, secret := range []*corev1.Secret{env, pull} {
		if secret == nil {
			continue
		}
		if _, err := c.clientset.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return PreDeployResult{}, fmt.Errorf("write the pre-deploy secret: %w", err)
		}
	}
	created, err := c.clientset.BatchV1().Jobs(namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return PreDeployResult{}, fmt.Errorf("start the pre-deploy command: %w", err)
	}
	if err := c.ownSecrets(ctx, namespace, created, env, pull); err != nil {
		return PreDeployResult{}, err
	}
	runtimeClass := ""
	if job.Spec.Template.Spec.RuntimeClassName != nil {
		runtimeClass = *job.Spec.Template.Spec.RuntimeClassName
	}
	return c.awaitPreDeploy(ctx, namespace, job.Name, runtimeClass, timeout)
}

// ownSecrets hands the copies to the Job, so a control plane that dies mid-run
// leaves nothing. A copy that cannot be handed over fails the run: the caller's
// cleanup removes it, where an unowned one would wait for a sweep.
func (c *Client) ownSecrets(ctx context.Context, namespace string, owner *batchv1.Job, secrets ...*corev1.Secret) error {
	for _, secret := range secrets {
		if secret == nil {
			continue
		}
		stored, err := c.clientset.CoreV1().Secrets(namespace).Get(ctx, secret.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("read the pre-deploy secret %s: %w", secret.Name, err)
		}
		stored.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: owner.Name, UID: owner.UID}}
		if _, err := c.clientset.CoreV1().Secrets(namespace).Update(ctx, stored, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("hand the pre-deploy secret %s to its job: %w", secret.Name, err)
		}
	}
	return nil
}

func (c *Client) awaitPreDeploy(ctx context.Context, namespace, name, runtimeClass string, timeout time.Duration) (PreDeployResult, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout+preDeployGrace)
	defer cancel()
	var result PreDeployResult
	fetchFailed := ""
	waitCtx = OnImageRetry(waitCtx, func(why string) { fetchFailed = why })
	err := wait.PollUntilContextCancel(waitCtx, appRolloutPollInterval, true, func(pollCtx context.Context) (bool, error) {
		job, err := c.clientset.BatchV1().Jobs(namespace).Get(pollCtx, name, metav1.GetOptions{})
		if err != nil {
			return false, fmt.Errorf("read the pre-deploy job: %w", err)
		}
		if done, deadline := jobFinished(job); done {
			result.TimedOut = deadline
			return true, nil
		}
		if reason, message, bad := c.preDeployPodProblem(pollCtx, namespace, name, runtimeClass); bad {
			result.Failure = strings.TrimSpace(reason + ": " + message)
			return true, nil
		}
		return false, nil
	})
	if ctx.Err() != nil {
		return PreDeployResult{}, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		result.TimedOut = true
	} else if err != nil {
		return PreDeployResult{}, err
	}
	if result.TimedOut && fetchFailed != "" { // the command never ran, its image was still missing
		result.TimedOut, result.Failure = false, fetchFailed
	}
	c.readPreDeployPod(context.WithoutCancel(ctx), namespace, name, &result)
	return result, nil
}

// jobFinished reads the Job's conditions: done once it completed or failed,
// and whether it failed by running out its deadline.
func jobFinished(job *batchv1.Job) (done, deadline bool) {
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return true, false
		case batchv1.JobFailed:
			return true, condition.Reason == "DeadlineExceeded"
		}
	}
	return false, false
}

func (c *Client) preDeployPodProblem(ctx context.Context, namespace, job, runtimeClass string) (string, string, bool) {
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: jobNameSelector + job})
	if err != nil {
		return "", "", false
	}
	now := time.Now()
	for _, pod := range c.settledPods(ctx, namespace, pods.Items) {
		if reason, message, bad := podProblem(pod, runtimeClass, now); bad {
			return reason, message, true
		}
	}
	return "", "", false
}

// readPreDeployPod fills in the exit code and the end of the output from the run's pod.
func (c *Client) readPreDeployPod(ctx context.Context, namespace, job string, result *PreDeployResult) {
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: jobNameSelector + job})
	if err != nil || len(pods.Items) == 0 {
		return
	}
	pod := pods.Items[0]
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Terminated != nil {
			result.ExitCode = int(status.State.Terminated.ExitCode)
		}
	}
	if len(pod.Spec.Containers) == 0 && len(pod.Status.ContainerStatuses) == 0 {
		return
	}
	container := ""
	if len(pod.Spec.Containers) > 0 {
		container = pod.Spec.Containers[0].Name
	}
	limit, tail := int64(preDeployOutputBytes), preDeployOutputLines
	stream, err := c.clientset.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: container, LimitBytes: &limit, TailLines: &tail}).Stream(ctx)
	if err != nil {
		return
	}
	defer stream.Close()
	var buffer bytes.Buffer
	_, _ = io.Copy(&buffer, io.LimitReader(stream, preDeployOutputBytes))
	result.Output = buffer.String()
}

// removePreDeploy deletes the Job (and with it its pods) and the Secrets, then
// waits for the pods to be gone so the namespace quota is free again.
func (c *Client) removePreDeploy(ctx context.Context, namespace string, job *batchv1.Job, secrets ...*corev1.Secret) {
	background := metav1.DeletePropagationBackground
	if err := c.clientset.BatchV1().Jobs(namespace).Delete(ctx, job.Name, metav1.DeleteOptions{PropagationPolicy: &background}); err != nil && !apierrors.IsNotFound(err) {
		log.Printf("pre-deploy %s/%s: remove the job: %v", namespace, job.Name, err)
	}
	for _, secret := range secrets {
		if secret == nil {
			continue
		}
		if err := c.clientset.CoreV1().Secrets(namespace).Delete(ctx, secret.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			log.Printf("pre-deploy %s/%s: remove secret %s: %v", namespace, job.Name, secret.Name, err)
		}
	}
	if err := c.waitForPodsGone(ctx, namespace, jobNameSelector+job.Name, preDeployCleanup, allPods); err != nil {
		log.Printf("pre-deploy %s/%s: its pod did not go away: %v", namespace, job.Name, err)
	}
}

// DeployLogTail reads the end of the log of the pods the Deployment's newest
// revision started: what the new copies said before they were given up on.
func (c *Client) DeployLogTail(ctx context.Context, namespace, _, name, _ string, lines int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, appLogReadTimeout)
	defer cancel()
	dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read app deployment: %w", err)
	}
	rs := c.currentReplicaSet(ctx, namespace, dep)
	if rs == nil || dep.Spec.Selector == nil {
		return "", nil
	}
	selector := metav1.FormatLabelSelector(dep.Spec.Selector)
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", fmt.Errorf("list app pods: %w", err)
	}
	var out []string
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !hasOwner(pod.OwnerReferences, rs.UID) || len(pod.Spec.Containers) == 0 {
			continue
		}
		text, err := c.podLogText(ctx, namespace, pod, int64(lines))
		if err != nil {
			return "", err
		}
		out = append(out, prefixedLines(pod.Name, text)...)
	}
	return strings.Join(out, "\n"), nil
}

// prefixedLines names the copy on each non-empty line of its log.
func prefixedLines(pod, text string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line != "" {
			out = append(out, CopyLabel(pod)+": "+line)
		}
	}
	return out
}

// podLogText reads the end of the pod's log, from before its last restart when it restarted:
// a crashing container says why in the run that ended.
func (c *Client) podLogText(ctx context.Context, namespace string, pod *corev1.Pod, lines int64) (string, error) {
	limit := int64(maxAppLogBytes / maxAppLogPods)
	stream, err := c.clientset.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: pod.Spec.Containers[0].Name, Previous: restarted(pod), TailLines: &lines, LimitBytes: &limit}).Stream(ctx)
	if apierrors.IsBadRequest(err) || apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read logs of %s: %w", pod.Name, err)
	}
	defer stream.Close()
	body, err := io.ReadAll(io.LimitReader(stream, limit))
	if err != nil {
		return "", fmt.Errorf("read logs of %s: %w", pod.Name, err)
	}
	return string(body), nil
}

// RollBackAppWorkload puts the previous deploy's workload back where a failed
// one was applied. It does not wait for it: the caller waits with WaitForAppRollout,
// outside any lease it held to switch. With nothing to restore it stops the failed
// deploy's copies instead, so a first deploy that never became healthy does not
// keep crash-looping; the deployment stays, and the log is already in the report.
func (c *Client) RollBackAppWorkload(ctx context.Context, namespace, failedDeployID string, restore *AppWorkload) error {
	if restore == nil {
		return c.stopDeployCopies(ctx, namespace, failedDeployID)
	}
	return c.ApplyAppWorkload(ctx, namespace, restore)
}

// stopDeployCopies scales to zero the deployments that still run the given deploy.
func (c *Client) stopDeployCopies(ctx context.Context, namespace, deployID string) error {
	list, err := c.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list the app deployments: %w", err)
	}
	for _, dep := range list.Items {
		if dep.Annotations[appDeployAnnotation] != deployID {
			continue
		}
		err := c.updateAppDeployment(ctx, namespace, dep.Name, func(dep *appsv1.Deployment) error {
			if dep.Annotations[appDeployAnnotation] == deployID {
				zero := int32(0)
				dep.Spec.Replicas = &zero
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

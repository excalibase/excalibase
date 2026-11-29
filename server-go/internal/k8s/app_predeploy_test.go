package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func preDeployApp() *apphost.App {
	app := minimalApp()
	app.Args = []string{"serve"}
	app.PreDeployCommand = []string{"migrate", "up"}
	app.Env = []apphost.EnvVar{{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: ownSecret(app, "STRIPE_KEY")}}
	return app
}

func renderPreDeploy(t *testing.T, app *apphost.App) *AppWorkload {
	t.Helper()
	workload, err := RenderPreDeploy(testNamespace, app, newResolver(), testRenderOptions)
	if err != nil {
		t.Fatalf("RenderPreDeploy: %v", err)
	}
	return workload
}

func TestRenderPreDeploy_RunsTheCommandInsteadOfTheArgsUnderTheAppsOwnLimits(t *testing.T) {
	app := preDeployApp()
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	workload := renderPreDeploy(t, app)
	container := workload.Deployment.Spec.Template.Spec.Containers[0]
	if strings.Join(container.Args, " ") != "migrate up" {
		t.Errorf("args = %v, want the pre-deploy command, not the app's own", container.Args)
	}
	if workload.Disk != nil {
		t.Error("the pre-deploy command runs without the app's disk, which the serving copy holds")
	}
	live := mustRenderSecret(t, app)
	liveContainer := live.Deployment.Spec.Template.Spec.Containers[0]
	if container.Resources.Limits.Memory().Cmp(*liveContainer.Resources.Limits.Memory()) != 0 ||
		container.Resources.Limits.Cpu().Cmp(*liveContainer.Resources.Limits.Cpu()) != 0 {
		t.Errorf("limits differ from the app's: %v vs %v", container.Resources.Limits, liveContainer.Resources.Limits)
	}
	if *container.SecurityContext.ReadOnlyRootFilesystem != true || *container.SecurityContext.AllowPrivilegeEscalation != false {
		t.Error("the one-off container must keep the app's sandbox settings")
	}
	if app.Args[0] != "serve" || len(app.PreDeployCommand) != 2 {
		t.Error("rendering must not change the app it was given")
	}
}

func mustRenderSecret(t *testing.T, app *apphost.App) *AppWorkload {
	t.Helper()
	withoutDisk := *app
	withoutDisk.Disk = nil
	workload, err := RenderAppWorkload(testNamespace, &withoutDisk, newResolver(), testRenderOptions)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return workload
}

func TestRenderPreDeploy_RefusesAnAppWithoutACommand(t *testing.T) {
	app := minimalApp()
	if _, err := RenderPreDeploy(testNamespace, app, newResolver(), testRenderOptions); err == nil {
		t.Fatal("an app with no pre-deploy command has nothing to render")
	}
}

func builtPreDeployJob(t *testing.T) (*batchv1.Job, *corev1.Secret, *corev1.Secret) {
	t.Helper()
	job, env, pull, err := preDeployJob(testNamespace, renderPreDeploy(t, preDeployApp()), 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return job, env, pull
}

func TestPreDeployJob_RunsOnceInTimeAsAOneOffThatServesNothing(t *testing.T) {
	job, _, _ := builtPreDeployJob(t)
	if job.Name != "predeploy-"+testDeployID {
		t.Errorf("job name = %q", job.Name)
	}
	if *job.Spec.BackoffLimit != 0 || *job.Spec.ActiveDeadlineSeconds != 90 {
		t.Errorf("backoff %d, deadline %d: it must run once and be time-limited", *job.Spec.BackoffLimit, *job.Spec.ActiveDeadlineSeconds)
	}
	pod := job.Spec.Template.Spec
	if pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restart policy = %s", pod.RestartPolicy)
	}
	container := pod.Containers[0]
	if len(container.Ports) != 0 || container.Lifecycle != nil {
		t.Errorf("a one-off container serves nothing: ports %v lifecycle %v", container.Ports, container.Lifecycle)
	}
	if container.ReadinessProbe == nil || container.ReadinessProbe.Exec == nil {
		t.Fatal("the pod carries the app's labels, so it must never read as ready to the Service")
	}
}

func TestPreDeployJob_ReadsItsOwnCopyOfTheSecretNotTheLiveApps(t *testing.T) {
	job, env, pull := builtPreDeployJob(t)
	if env == nil || env.Name != "predeploy-"+testDeployID+"-env" {
		t.Fatalf("env secret = %+v: the one-off run needs a secret of its own, not the live app's", env)
	}
	for _, variable := range job.Spec.Template.Spec.Containers[0].Env {
		if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef.Name != env.Name {
			t.Errorf("variable %s still reads %s", variable.Name, variable.ValueFrom.SecretKeyRef.Name)
		}
	}
	if string(env.Data["STRIPE_KEY"]) != testStripeKey {
		t.Error("the copied secret must hold the new deploy's value")
	}
	if pull != nil {
		t.Errorf("no registry credential was given, got a pull secret %v", pull.Name)
	}
}

func TestPreDeployJob_KeepsTheSandboxAndIsLabelledWithItsDeploy(t *testing.T) {
	job, _, _ := builtPreDeployJob(t)
	pod := job.Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || pod.RuntimeClassName == nil || *pod.RuntimeClassName != testRuntimeClass {
		t.Error("no cluster token, and the app's sandbox runtime")
	}
	if job.Spec.Template.Labels["excalibase.io/pre-deploy"] != testDeployID {
		t.Errorf("labels = %v", job.Spec.Template.Labels)
	}
}

func TestPreDeployJob_CopiesThePullSecretUnderItsOwnName(t *testing.T) {
	app := preDeployApp()
	opts := testRenderOptions
	opts.PullAuth = &RegistryAuth{Registry: "ghcr.io", Username: "u", Password: "p"}
	workload, err := RenderPreDeploy(testNamespace, app, newResolver(), opts)
	if err != nil {
		t.Fatal(err)
	}
	job, _, pull, err := preDeployJob(testNamespace, workload, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if pull == nil || pull.Name != "predeploy-"+testDeployID+"-pull" {
		t.Fatalf("pull secret = %+v", pull)
	}
	if refs := job.Spec.Template.Spec.ImagePullSecrets; len(refs) != 1 || refs[0].Name != pull.Name {
		t.Errorf("image pull secrets = %v", refs)
	}
}

// playJob is the Job controller for one pre-deploy: the created Job ends the way the test says.
func playJob(clientset *fake.Clientset, exitCode int32, waiting string) *[]*batchv1.Job {
	created := &[]*batchv1.Job{}
	clientset.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		*created = append(*created, job.DeepCopy())
		status := corev1.ContainerStatus{Name: job.Spec.Template.Spec.Containers[0].Name}
		switch {
		case waiting != "":
			status.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting, Message: "pull access denied"}
		default:
			condition := batchv1.JobComplete
			if exitCode != 0 {
				condition = batchv1.JobFailed
			}
			job.Status.Conditions = []batchv1.JobCondition{{Type: condition, Status: corev1.ConditionTrue}}
			status.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: exitCode}
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-x", Namespace: job.Namespace, Labels: map[string]string{"job-name": job.Name}},
			Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{status}},
		}
		return false, nil, clientset.Tracker().Add(pod)
	})
	clientset.PrependReactor("delete", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		_ = clientset.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), action.GetNamespace(), action.(k8stesting.DeleteAction).GetName()+"-x")
		return false, nil, nil
	})
	return created
}

func secretNames(t *testing.T, c *Client) []string {
	t.Helper()
	list, err := c.clientset.CoreV1().Secrets(testNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return namesOf(list.Items)
}

func TestRunPreDeploy_SuccessLeavesNothingBehind(t *testing.T) {
	c := newFakeClient()
	created := playJob(c.clientset.(*fake.Clientset), 0, "")
	result, err := c.RunPreDeploy(context.Background(), testNamespace, renderPreDeploy(t, preDeployApp()), time.Minute)
	if err != nil {
		t.Fatalf("RunPreDeploy: %v", err)
	}
	if result.ExitCode != 0 || result.TimedOut || result.Failure != "" {
		t.Fatalf("result = %+v", result)
	}
	if len(*created) != 1 {
		t.Fatalf("jobs created = %d", len(*created))
	}
	if left := secretNames(t, c); len(left) != 0 {
		t.Errorf("the run's secrets must be removed, left: %v", left)
	}
	jobs, _ := c.clientset.BatchV1().Jobs(testNamespace).List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Errorf("the job must be removed, left %d", len(jobs.Items))
	}
}

func TestRunPreDeploy_AFailingCommandReportsItsExitCodeAndOutput(t *testing.T) {
	c := newFakeClient()
	playJob(c.clientset.(*fake.Clientset), 3, "")
	result, err := c.RunPreDeploy(context.Background(), testNamespace, renderPreDeploy(t, preDeployApp()), time.Minute)
	if err != nil {
		t.Fatalf("a failing command is a result, not an error: %v", err)
	}
	if result.ExitCode != 3 {
		t.Errorf("exit code = %d, want 3", result.ExitCode)
	}
	if result.Output == "" {
		t.Error("the output (here the fake cluster's log) must be carried back")
	}
	if left := secretNames(t, c); len(left) != 0 {
		t.Errorf("a failed run must clean up too, left: %v", left)
	}
}

func TestRunPreDeploy_AnImageThatCannotBePulledFailsAtOnce(t *testing.T) {
	c := newFakeClient()
	playJob(c.clientset.(*fake.Clientset), 0, "ErrImagePull")
	started := time.Now()
	result, err := c.RunPreDeploy(context.Background(), testNamespace, renderPreDeploy(t, preDeployApp()), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Failure, "ErrImagePull") {
		t.Errorf("failure = %q, want the pull reason", result.Failure)
	}
	if time.Since(started) > 10*time.Second {
		t.Error("a pull that cannot succeed must not wait out the timeout")
	}
}

func TestRunPreDeploy_ACommandThatNeverEndsIsTimedOut(t *testing.T) {
	preDeployGrace = 0
	t.Cleanup(func() { preDeployGrace = 30 * time.Second })
	c := newFakeClient()
	// The job is created and nothing ever completes it.
	c.clientset.(*fake.Clientset).PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) { return false, nil, nil })
	result, err := c.RunPreDeploy(context.Background(), testNamespace, renderPreDeploy(t, preDeployApp()), 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut {
		t.Fatalf("result = %+v, want a timeout", result)
	}
	if left := secretNames(t, c); len(left) != 0 {
		t.Errorf("a timed out run must clean up, left: %v", left)
	}
}

func TestRunPreDeploy_ACancelledDeployStillCleansUp(t *testing.T) {
	c := newFakeClient()
	c.clientset.(*fake.Clientset).PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) { return false, nil, nil })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := c.RunPreDeploy(ctx, testNamespace, renderPreDeploy(t, preDeployApp()), time.Minute); err == nil {
		t.Fatal("a cancelled run must say so")
	}
	if left := secretNames(t, c); len(left) != 0 {
		t.Errorf("a cancelled run must clean up, left: %v", left)
	}
}

func seedRollout(t *testing.T, c *Client, restarted bool) {
	t.Helper()
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "app-web", Namespace: testNamespace, UID: "dep-uid",
			Annotations: map[string]string{revisionAnnotation: "3", appDeployAnnotation: "new"}},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"excalibase.io/app": "app-01H"}}},
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs-new", Namespace: testNamespace, UID: "rs-new-uid",
		Annotations: map[string]string{revisionAnnotation: "3"}, OwnerReferences: []metav1.OwnerReference{{UID: "dep-uid"}}}}
	oldRS := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs-old", Namespace: testNamespace, UID: "rs-old-uid",
		Annotations: map[string]string{revisionAnnotation: "2"}, OwnerReferences: []metav1.OwnerReference{{UID: "dep-uid"}}}}
	newPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-new", Namespace: testNamespace,
		Labels: map[string]string{"excalibase.io/app": "app-01H"}, OwnerReferences: []metav1.OwnerReference{{UID: "rs-new-uid"}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}}
	if restarted {
		newPod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "web", RestartCount: 2}}
	}
	oldPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: testNamespace,
		Labels: map[string]string{"excalibase.io/app": "app-01H"}, OwnerReferences: []metav1.OwnerReference{{UID: "rs-old-uid"}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}}
	for _, object := range []runtime.Object{dep, rs, oldRS, newPod, oldPod} {
		if err := c.clientset.(*fake.Clientset).Tracker().Add(object); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeployLogTail_ReadsOnlyThePodsOfTheNewRevision(t *testing.T) {
	c := newFakeClient()
	seedRollout(t, c, true)
	tail, err := c.DeployLogTail(context.Background(), testNamespace, "app-01H", "app-web", "new", 20)
	if err != nil {
		t.Fatalf("DeployLogTail: %v", err)
	}
	if !strings.Contains(tail, "web-new") {
		t.Errorf("tail = %q, want the new revision's pod", tail)
	}
	if strings.Contains(tail, "web-old") {
		t.Errorf("tail = %q: the serving pod's log is not why the deploy failed", tail)
	}
}

func TestRollBackAppWorkload_ReappliesThePreviousWorkloadAndWaitsForIt(t *testing.T) {
	c := newFakeClient()
	converge(t, c, "app-web")
	previous := mustRender(t, minimalApp(), newResolver())
	previous.Deployment.Annotations = map[string]string{appDeployAnnotation: "previous"}
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, previous); err != nil {
		t.Fatal(err)
	}
	failed := mustRender(t, minimalApp(), newResolver())
	failed.Deployment.Annotations = map[string]string{appDeployAnnotation: "failed"}
	failed.Deployment.Spec.Template.Spec.Containers[0].Image = "ghcr.io/acme/web:broken"
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, failed); err != nil {
		t.Fatal(err)
	}
	if err := c.RollBackAppWorkload(context.Background(), testNamespace, "failed", previous, time.Second); err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	dep, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), "app-web", metav1.GetOptions{})
	if dep.Spec.Template.Spec.Containers[0].Image != "ghcr.io/acme/web:1.4.2" || dep.Annotations[appDeployAnnotation] != "previous" {
		t.Errorf("the deployment still runs %s for deploy %s", dep.Spec.Template.Spec.Containers[0].Image, dep.Annotations[appDeployAnnotation])
	}
}

func TestRollBackAppWorkload_WithNothingToRestoreDoesNothing(t *testing.T) {
	c := newFakeClient()
	if err := c.RollBackAppWorkload(context.Background(), testNamespace, "failed", nil, time.Second); err != nil {
		t.Fatalf("no previous deploy is not an error: %v", err)
	}
}

// converge keeps the deployment reading as rolled out whatever spec is applied to it.
func converge(t *testing.T, c *Client, name string) {
	t.Helper()
	c.clientset.(*fake.Clientset).PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		dep := action.(k8stesting.UpdateAction).GetObject().(*appsv1.Deployment)
		replicas := int32(1)
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
		dep.Status = appsv1.DeploymentStatus{ObservedGeneration: dep.Generation, UpdatedReplicas: replicas, Replicas: replicas, AvailableReplicas: replicas}
		return false, nil, nil
	})
}

func TestRunPreDeploy_ASecretThatCannotBeHandedToTheJobFailsTheRunAndLeavesNothing(t *testing.T) {
	c := newFakeClient()
	clientset := c.clientset.(*fake.Clientset)
	playJob(clientset, 0, "")
	clientset.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the API server is gone")
	})
	_, err := c.RunPreDeploy(context.Background(), testNamespace, renderPreDeploy(t, preDeployApp()), time.Minute)
	if err == nil || !strings.Contains(err.Error(), "the API server is gone") {
		t.Fatalf("a secret that cannot be owned must fail the run, got %v", err)
	}
	clientset.ReactionChain = nil
	if left := secretNames(t, c); len(left) != 0 {
		t.Errorf("the run's secrets must be removed, left: %v", left)
	}
}

func TestRollBackAppWorkload_WithNothingToRestoreStopsTheFailedCopies(t *testing.T) {
	c := newFakeClient()
	failed := mustRender(t, minimalApp(), newResolver())
	failed.Deployment.Annotations = map[string]string{appDeployAnnotation: "failed"}
	failed.Deployment.Spec.Replicas = ptrTo(int32(2))
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, failed); err != nil {
		t.Fatal(err)
	}
	if err := c.RollBackAppWorkload(context.Background(), testNamespace, "failed", nil, time.Second); err != nil {
		t.Fatalf("no previous deploy is not an error: %v", err)
	}
	dep, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), "app-web", metav1.GetOptions{})
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
		t.Errorf("the failing copies must be stopped, replicas = %v", dep.Spec.Replicas)
	}
}

func TestRollBackAppWorkload_WithNothingToRestoreLeavesAnotherDeploysCopiesAlone(t *testing.T) {
	c := newFakeClient()
	other := mustRender(t, minimalApp(), newResolver())
	other.Deployment.Annotations = map[string]string{appDeployAnnotation: "newer"}
	other.Deployment.Spec.Replicas = ptrTo(int32(2))
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, other); err != nil {
		t.Fatal(err)
	}
	if err := c.RollBackAppWorkload(context.Background(), testNamespace, "failed", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	dep, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), "app-web", metav1.GetOptions{})
	if *dep.Spec.Replicas != 2 {
		t.Errorf("a newer deploy's copies were stopped: %d", *dep.Spec.Replicas)
	}
}

func ptrTo[T any](value T) *T { return &value }

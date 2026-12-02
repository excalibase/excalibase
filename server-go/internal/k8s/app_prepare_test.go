package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func preparedDiskWorkload(t *testing.T) *AppWorkload {
	t.Helper()
	app := minimalApp()
	app.ID = "app-01h"
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	return mustRender(t, app, newResolver())
}

// servingApp is the Deployment and the ready pod the app runs now, on node.
func servingApp(workload *AppWorkload, node string) []*corev1.Pod {
	selector := workload.Deployment.Spec.Selector.MatchLabels
	return []*corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "old-pod", Namespace: testNamespace, Labels: selector},
		Spec:       corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}}
}

func prepareClient(workload *AppWorkload, node string, pulled func(*corev1.Pod)) (*Client, *fake.Clientset) {
	objects := []runtime.Object{workload.Deployment.DeepCopy()}
	if node != "" {
		for _, pod := range servingApp(workload, node) {
			objects = append(objects, pod)
		}
	}
	clientset := fake.NewSimpleClientset(objects...)
	// There is no Job controller: a created Job gets the pod it would make, and a deleted one takes it away.
	clientset.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-x", Namespace: job.Namespace,
			Labels: job.Spec.Template.Labels}, Spec: *job.Spec.Template.Spec.DeepCopy()}
		if pulled != nil {
			pulled(pod)
		}
		return false, nil, clientset.Tracker().Add(pod)
	})
	clientset.PrependReactor("delete", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		name := action.(k8stesting.DeleteAction).GetName() + "-x"
		_ = clientset.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), action.GetNamespace(), name)
		return false, nil, nil
	})
	return &Client{clientset: clientset}, clientset
}

func imagePulled(pod *corev1.Pod) {
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: pod.Spec.Containers[0].Name, ImageID: "sha256:abc"}}
}

// createdJobs are the spare Jobs the client was asked to create.
func createdJobs(clientset *fake.Clientset) []*batchv1.Job {
	var jobs []*batchv1.Job
	for _, action := range clientset.Actions() {
		if create, ok := action.(k8stesting.CreateAction); ok && action.GetVerb() == "create" && action.GetResource().Resource == "jobs" {
			jobs = append(jobs, create.GetObject().(*batchv1.Job))
		}
	}
	return jobs
}

// createdPods are the pods those Jobs would run.
func createdPods(clientset *fake.Clientset) []*corev1.Pod {
	var pods []*corev1.Pod
	for _, job := range createdJobs(clientset) {
		pods = append(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job.Name, Labels: job.Spec.Template.Labels},
			Spec: job.Spec.Template.Spec})
	}
	return pods
}

func TestPrepareAppSwitch_PullsTheNewImageOnTheNodeThatHoldsTheDisk(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	pods := createdPods(clientset)
	if len(pods) != 1 {
		t.Fatalf("one pull pod expected, got %d", len(pods))
	}
	pod := pods[0]
	if pod.Spec.NodeName != "node-7" {
		t.Errorf("node %q: the pull belongs on the node the old copy runs on", pod.Spec.NodeName)
	}
	if got, want := pod.Spec.Containers[0].Image, workload.Deployment.Spec.Template.Spec.Containers[0].Image; got != want {
		t.Errorf("image %q, want the new deploy's %q", got, want)
	}
}

func TestPrepareAppSwitch_TheSpareNeverTouchesTheDiskOrRunsAppCode(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	pod := createdPods(clientset)[0]
	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil {
			t.Errorf("the pull pod must never mount the disk: %+v", volume)
		}
	}
	container := pod.Spec.Containers[0]
	if len(container.VolumeMounts) != 0 || len(container.Env) != 0 || len(container.Ports) != 0 || container.ReadinessProbe != nil {
		t.Errorf("the pull pod carries nothing of the app's runtime: %+v", container)
	}
	if len(container.Command) == 0 || len(container.Args) != 0 {
		t.Errorf("the image's own command must be replaced so no app code starts: %v %v", container.Command, container.Args)
	}
	selector := labels.SelectorFromSet(workload.Deployment.Spec.Selector.MatchLabels)
	if selector.Matches(labels.Set(pod.Labels)) {
		t.Errorf("labels %v would put the spare pod behind the app's Service", pod.Labels)
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restart policy %q", pod.Spec.RestartPolicy)
	}
}

func TestPrepareAppSwitch_ReturnsAsSoonAsTheImageIsThere(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, _ := prepareClient(workload, "node-7", imagePulled)
	start := time.Now()
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Minute); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s: a pulled image must end the wait", time.Since(start))
	}
}

func TestPrepareAppSwitch_APodThatIsNotReadyDoesNotServe(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	old, _ := clientset.CoreV1().Pods(testNamespace).Get(context.Background(), "old-pod", metav1.GetOptions{})
	old.Status.Conditions[0].Status = corev1.ConditionFalse
	if _, err := clientset.CoreV1().Pods(testNamespace).Update(context.Background(), old, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := createdPods(clientset); len(got) != 0 {
		t.Errorf("a pod that is not ready serves nothing, so nothing is gained by preparing: %d", len(got))
	}
}

func TestPrepareAppSwitch_RemovesTheSpareWhenDone(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	pods, _ := clientset.CoreV1().Pods(testNamespace).List(context.Background(), metav1.ListOptions{})
	for _, pod := range pods.Items {
		if pod.Name != "old-pod" {
			t.Errorf("the spare pod %s must be gone", pod.Name)
		}
	}
	if jobs, _ := clientset.BatchV1().Jobs(testNamespace).List(context.Background(), metav1.ListOptions{}); len(jobs.Items) != 0 {
		t.Errorf("the spare Job must be gone: %d left", len(jobs.Items))
	}
}

// The spare cannot run code of the image whatever the image ships: its command is a directory.
func TestPrepareAppSwitch_TheSpareCommandIsADirectoryNoImageCanExecute(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := createdPods(clientset)[0].Spec.Containers[0].Command; len(got) != 1 || got[0] != "/" {
		t.Errorf("command %v", got)
	}
}

// The deploy's own pull login is only written when the workload is applied, so the spare brings a copy.
func TestPrepareAppSwitch_TheSparePullsWithACopyOfThisDeploysLogin(t *testing.T) {
	workload := preparedDiskWorkload(t)
	workload.PullSecret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-pull", Namespace: testNamespace},
		Type: corev1.SecretTypeDockerConfigJson, Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte("{}")}}
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	secrets := ""
	for _, action := range clientset.Actions() {
		if create, ok := action.(k8stesting.CreateAction); ok && action.GetVerb() == "create" && action.GetResource().Resource == "secrets" {
			secrets = create.GetObject().(*corev1.Secret).Name
		}
	}
	pulls := createdPods(clientset)[0].Spec.ImagePullSecrets
	if secrets == "" || len(pulls) != 1 || pulls[0].Name != secrets || secrets == "web-pull" {
		t.Errorf("secret %q, pod uses %v: the spare needs its own copy of the new login", secrets, pulls)
	}
	if left, _ := clientset.CoreV1().Secrets(testNamespace).List(context.Background(), metav1.ListOptions{}); len(left.Items) != 0 {
		t.Errorf("the copy must go with the spare: %d left", len(left.Items))
	}
}

func TestPrepareAppSwitch_NothingServingMeansNothingToPrepare(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := createdPods(clientset); len(got) != 0 {
		t.Errorf("a first deploy has no node to prepare: %d pods", len(got))
	}
}

func TestPrepareAppSwitch_AnImageThatCannotBePulledFailsBeforeAnythingStops(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", func(pod *corev1.Pod) {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: pod.Spec.Containers[0].Name,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull access denied"}}}}
	})
	err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second)
	if !errors.Is(err, ErrPrepareSwitch) {
		t.Fatalf("err = %v, want ErrPrepareSwitch", err)
	}
	for _, action := range clientset.Actions() {
		if action.GetResource().Resource == "deployments" && action.GetVerb() != "get" && action.GetVerb() != "list" {
			t.Errorf("preparing must not change the Deployment: %s", action.GetVerb())
		}
	}
}

func TestPrepareAppSwitch_ASpareThatNeverRunsIsSkippedNotFatal(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, _ := prepareClient(workload, "node-7", nil) // the pod just sits there
	start := time.Now()
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, 50*time.Millisecond); err != nil {
		t.Fatalf("a slow spare only costs the saving, not the deploy: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the wait must be bounded by the timeout")
	}
}

// The client's rate limiter refuses a call that would pass the deadline before the deadline has: that is not a refused image.
func TestPrepareAppSwitch_AFailedReadOfTheSpareIsNotAFailedDeploy(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", nil)
	clientset.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.ListAction).GetListRestrictions().Labels.Matches(labels.Set{prepareLabel: deployIDOf(workload)}) {
			return true, nil, errors.New("client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
		}
		return false, nil, nil
	})
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, 50*time.Millisecond); err != nil {
		t.Fatalf("a read that failed costs the saving, not the deploy: %v", err)
	}
}

func init() { preparePollInterval = 5 * time.Millisecond }

// podsMountingTheDisk counts, in the pods the client was asked to create, the ones that mount a claim.
func podsMountingTheDisk(clientset *fake.Clientset) int {
	count := 0
	for _, pod := range createdPods(clientset) {
		for _, volume := range pod.Spec.Volumes {
			if volume.PersistentVolumeClaim != nil {
				count++
			}
		}
	}
	return count
}

func TestPrepareAppSwitch_AtMostOnePodMountsTheDiskThroughoutTheSwitch(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if workload.Deployment.Spec.Strategy.Type != "Recreate" {
		t.Fatalf("strategy %q: the Deployment must stop the old pod before it starts the new", workload.Deployment.Spec.Strategy.Type)
	}
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := podsMountingTheDisk(clientset); got != 0 {
		t.Errorf("preparing created %d pods that mount the disk; the old pod is the only writer until Recreate replaces it", got)
	}
	restored := preparedDiskWorkload(t)
	if restored.Deployment.Spec.Strategy.Type != "Recreate" {
		t.Errorf("the restore of the previous deploy uses %q, which could run two writers", restored.Deployment.Spec.Strategy.Type)
	}
}

func TestPrepareAppSwitch_TheSparePodCannotOutliveItsDeploymentOrTheDeadline(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, clientset := prepareClient(workload, "node-7", imagePulled)
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Second); err != nil {
		t.Fatal(err)
	}
	job := createdJobs(clientset)[0]
	pod := createdPods(clientset)[0]
	if pod.Spec.ActiveDeadlineSeconds == nil || *pod.Spec.ActiveDeadlineSeconds != int64(sparePodDeadline/time.Second) ||
		job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != int64(sparePodDeadline/time.Second) {
		t.Errorf("a spare nobody removes must fail by itself: %v", pod.Spec.ActiveDeadlineSeconds)
	}
	if len(job.OwnerReferences) != 1 || job.OwnerReferences[0].Kind != "Deployment" || job.OwnerReferences[0].Name != workload.Deployment.Name {
		t.Errorf("the app's Deployment must own the spare Job: %+v", job.OwnerReferences)
	}
	if pod.Labels[prepareAppLabel] != workload.Deployment.Spec.Selector.MatchLabels[AppLabelApp] {
		t.Errorf("a label of its own names the app the spare belongs to: %v", pod.Labels)
	}
}

func TestPrepareAppSwitch_ASpareThatFailedWithoutItsImageEndsTheWaitAtOnce(t *testing.T) {
	workload := preparedDiskWorkload(t)
	client, _ := prepareClient(workload, "node-7", func(pod *corev1.Pod) {
		pod.Status.Phase, pod.Status.Reason = corev1.PodFailed, "OutOfcpu"
	})
	start := time.Now()
	if err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, time.Minute); err != nil {
		t.Fatalf("a spare that cannot run costs the saving, not the deploy: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s: a failed spare must not be waited on", time.Since(start))
	}
}

func TestPrepareAppSwitch_TheSpareNeverCountsAsTheAppsPodsForRestartsOrCapacity(t *testing.T) {
	workload := preparedDiskWorkload(t)
	job, _ := spareJob(testNamespace, workload, "node-7", workload.Deployment)
	spare := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-x", Namespace: testNamespace, Labels: job.Spec.Template.Labels}, Spec: job.Spec.Template.Spec}
	spare.Status = corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "web", RestartCount: 3,
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 128, Reason: "StartError"}}}}}
	client := &Client{clientset: fake.NewSimpleClientset(spare)}
	appID := workload.Deployment.Spec.Selector.MatchLabels[AppLabelApp]
	restarts, err := client.AppRestarts(context.Background(), testNamespace, appID)
	if err != nil || restarts.Count != 0 || restarts.LastExitCode != nil {
		t.Errorf("the spare's exit 128 is not the app's: %+v %v", restarts, err)
	}
	live, err := client.LiveAppPods(context.Background(), testNamespace, appID)
	if err != nil || live != (AppPods{}) {
		t.Errorf("the spare is not a pod the rollout replaces: %+v %v", live, err)
	}
}

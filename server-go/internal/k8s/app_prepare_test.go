package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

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
	clientset.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		if pulled != nil {
			pulled(pod)
		}
		return false, nil, nil
	})
	return &Client{clientset: clientset}, clientset
}

func imagePulled(pod *corev1.Pod) {
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: pod.Spec.Containers[0].Name, ImageID: "sha256:abc"}}
}

func createdPods(clientset *fake.Clientset) []*corev1.Pod {
	var pods []*corev1.Pod
	for _, action := range clientset.Actions() {
		if create, ok := action.(k8stesting.CreateAction); ok && action.GetVerb() == "create" && action.GetResource().Resource == "pods" {
			pods = append(pods, create.GetObject().(*corev1.Pod))
		}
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
	pod := createdPods(clientset)[0]
	if pod.Spec.ActiveDeadlineSeconds == nil || *pod.Spec.ActiveDeadlineSeconds != int64(sparePodDeadline/time.Second) {
		t.Errorf("a spare nobody removes must fail by itself: %v", pod.Spec.ActiveDeadlineSeconds)
	}
	if len(pod.OwnerReferences) != 1 || pod.OwnerReferences[0].Kind != "Deployment" || pod.OwnerReferences[0].Name != workload.Deployment.Name {
		t.Errorf("the app's Deployment must own the spare: %+v", pod.OwnerReferences)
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
	spare := sparePod(testNamespace, workload, "node-7", workload.Deployment)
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

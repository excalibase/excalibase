package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

const (
	noLogin      = `Failed to pull image "r/web:1": failed to pull and unpack image "r/web:1": unexpected status from HEAD request: 401 Unauthorized`
	noSuchImage  = `Failed to pull image "r/web:1": rpc error: code = NotFound desc = failed to resolve reference "r/web:1": r/web:1: not found`
	slowRegistry = `Failed to pull image "r/web:1": failed to do request: Head "https://r/v2/web/manifests/1": dial tcp 10.0.0.1:443: i/o timeout`
	tooMany      = `Failed to pull image "r/web:1": unexpected status: 429 Too Many Requests: toomanyrequests: denied for now`
)

// fetchEvents numbers the recorded events: the tests' clock stands still, so the time does not tell them apart.
var fetchEvents atomic.Int64

// failedFetch records what the kubelet records for count failed fetches of a container's image.
func failedFetch(t *testing.T, c *Client, namespace, pod, field, message string, count int32) {
	t.Helper()
	events := c.clientset.CoreV1().Events(namespace)
	for _, text := range []string{message, "Error: ErrImagePull"} { // the second names no cause and is not a fetch
		event := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", pod, fetchEvents.Add(1)), Namespace: namespace},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod, FieldPath: field},
			Reason:         eventFailed, Message: text, Count: count, LastTimestamp: metav1.Now(),
		}
		if _, err := events.Create(context.Background(), event, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// fetchingPod is a rollout whose one pod waits with reason since now.
func fetchingPod(t *testing.T, reason string) *Client {
	t.Helper()
	status := waitingStatus(reason, 0)
	now := metav1.Now()
	status.StartTime = &now
	return seedRollingPod(t, status)
}

func rolledOut(t *testing.T, c *Client) {
	t.Helper()
	ctx := context.Background()
	dep, err := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, "app-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep.Status.UpdatedReplicas, dep.Status.Replicas, dep.Status.AvailableReplicas = 1, 1, 1
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// EXC-1549: the first fetch went out before the node had read the pull login; the second has it and the deploy goes
// online. Kubernetes keeps saying ImagePullBackOff while the second fetch runs.
func TestWaitForAppRollout_AFetchThatFailedOnceIsNotAFailedDeploy(t *testing.T) {
	for name, message := range map[string]string{
		"the login was not there yet": noLogin, "the image was not there yet": noSuchImage, "the registry was slow": slowRegistry,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := fetchingPod(t, "ImagePullBackOff")
				failedFetch(t, c, testNamespace, "app-web-abc", "spec.containers{web}", message, 1)
				time.AfterFunc(90*time.Second, func() { // a large image
					rolledOut(t, c)
				})
				var told []bool
				ctx := OnImageRetry(context.Background(), func(why string) { told = append(told, why != "") })
				if err := c.WaitForAppRollout(ctx, testNamespace, "app-web", testDeployID, 10*time.Minute); err != nil {
					t.Fatal(err)
				}
				if len(told) == 0 || slices.Contains(told, false) {
					t.Errorf("told %v, want that the image is being fetched again", told)
				}
			})
		})
	}
}

func TestWaitForAppRollout_AFetchThatFailedForGoodEndsTheDeploy(t *testing.T) {
	tests := []struct {
		name string
		seed func(*testing.T, *Client)
		want time.Duration
	}{
		{"refused twice", func(t *testing.T, c *Client) { podFetch(t, c, noLogin, 2) }, 0},
		{"no such image, twice", func(t *testing.T, c *Client) { podFetch(t, c, noSuchImage, 2) }, 0},
		{"no answer, three times in events of their own", func(t *testing.T, c *Client) {
			podFetch(t, c, slowRegistry, 1)
			podFetch(t, c, slowRegistry+" ", 1)
			podFetch(t, c, tooMany, 1)
		}, 0},
		{"no events to count by", func(*testing.T, *Client) {}, noEventsPatience},
		{"events that may not be read", func(_ *testing.T, c *Client) {
			c.clientset.(*fake.Clientset).PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("forbidden")
			})
		}, noEventsPatience},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := fetchingPod(t, "ErrImagePull")
				tt.seed(t, c)
				start := time.Now()
				err := c.WaitForAppRollout(context.Background(), testNamespace, "app-web", testDeployID, 10*time.Minute)
				if !errors.Is(err, ErrAppRollout) || !strings.Contains(err.Error(), "ErrImagePull: stuck") {
					t.Fatalf("err = %v, want the reason as before", err)
				}
				if took := time.Since(start); took < tt.want || took > tt.want+2*appRolloutPollInterval {
					t.Errorf("ended after %s, want %s", took, tt.want)
				}
			})
		})
	}
}

func podFetch(t *testing.T, c *Client, message string, count int32) {
	t.Helper()
	time.Sleep(time.Millisecond)
	failedFetch(t, c, testNamespace, "app-web-abc", "spec.containers{web}", message, count)
}

// What is not this container's own failed fetch does not count, and a registry without an answer has three tries.
func TestWaitForAppRollout_CountsOnlyTheContainersOwnFetches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := fetchingPod(t, "ErrImagePull")
		podFetch(t, c, slowRegistry, 2)
		failedFetch(t, c, testNamespace, "app-web-abc", "spec.containers{sidecar}", noLogin, 5)
		failedFetch(t, c, testNamespace, "app-web-old", "spec.containers{web}", noLogin, 5)
		start := time.Now()
		err := c.WaitForAppRollout(context.Background(), testNamespace, "app-web", testDeployID, 5*time.Minute)
		if took := time.Since(start); took < 5*time.Minute {
			t.Errorf("ended after %s, want the wait to run out", took)
		}
		if !errors.Is(err, ErrAppRollout) || !strings.Contains(err.Error(), "ErrImagePull: stuck") {
			t.Errorf("err = %v, want it to name the image that could not be fetched", err)
		}
	})
}

func TestRunPreDeploy_WaitsForTheSecondFetch(t *testing.T) {
	for _, fetches := range []int32{1, 2} {
		t.Run(fmt.Sprint(fetches), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newFakeClient()
				clientset := c.clientset.(*fake.Clientset)
				playJob(clientset, 0, "ErrImagePull")
				workload := renderPreDeploy(t, preDeployApp())
				time.AfterFunc(time.Second, func() {
					pods, _ := clientset.CoreV1().Pods(testNamespace).List(context.Background(), metav1.ListOptions{})
					failedFetch(t, c, testNamespace, pods.Items[0].Name, "", noLogin, fetches)
				})
				start := time.Now()
				result, err := c.RunPreDeploy(context.Background(), testNamespace, startedNow(clientset, workload), 30*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				if result.TimedOut || !strings.Contains(result.Failure, "ErrImagePull") {
					t.Errorf("after %d failed fetches: %+v, want the image named", fetches, result)
				}
				if early := time.Since(start) < 30*time.Second; early != (fetches == 2) {
					t.Errorf("after %d failed fetches: ended after %s", fetches, time.Since(start))
				}
			})
		})
	}
}

// startedNow gives every pod of the fake cluster a start time, as the kubelet does.
func startedNow[T any](clientset *fake.Clientset, workload T) T {
	clientset.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		found, err := clientset.Tracker().List(action.GetResource(), corev1.SchemeGroupVersion.WithKind("Pod"), action.GetNamespace())
		if err != nil {
			return true, nil, err
		}
		pods := found.DeepCopyObject().(*corev1.PodList)
		now := metav1.Now()
		for i := range pods.Items {
			pods.Items[i].Status.StartTime = &now
		}
		return true, pods, nil
	})
	return workload
}

// A disk goes to one copy at a time, so a switch that goes on stops the old copy: it does not while the image could not
// be fetched, also when the time for it is over before the last try.
func TestPrepareAppSwitch_WaitsForTheSecondFetch(t *testing.T) {
	for name, tt := range map[string]secondFetch{
		"the second fetch works":                 {1, true, false, 20 * time.Second},
		"the second fetch is not over in time":   {1, false, true, 30 * time.Second},
		"the second fetch is the last, it fails": {2, false, true, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, tt.prepare) })
	}
}

type secondFetch struct {
	fetches int32
	works   bool
	refused bool
	took    time.Duration
}

func (tt secondFetch) prepare(t *testing.T) {
	workload := preparedDiskWorkload(t)
	var spare *corev1.Pod
	client, clientset := prepareClient(workload, "node-7", func(pod *corev1.Pod) {
		now := metav1.Now()
		pod.Status.StartTime = &now
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: pod.Spec.Containers[0].Name,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "back-off"}}}}
		spare = pod
	})
	time.AfterFunc(time.Second, func() {
		failedFetch(t, client, testNamespace, spare.Name, "", noLogin, tt.fetches)
	})
	if tt.works {
		time.AfterFunc(20*time.Second, func() {
			pulled := spare.DeepCopy()
			imagePulled(pulled)
			if err := clientset.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), pulled, testNamespace); err != nil {
				t.Error(err)
			}
		})
	}
	start := time.Now()
	err := client.PrepareAppSwitch(context.Background(), testNamespace, workload.Deployment.Name, workload, 30*time.Second)
	if errors.Is(err, ErrPrepareSwitch) != tt.refused || (err != nil) != tt.refused {
		t.Errorf("%v, want refused %v", err, tt.refused)
	}
	if took := time.Since(start); took < tt.took-time.Second || took > tt.took+5*time.Second {
		t.Errorf("ended after %s, want %s", took, tt.took)
	}
}

func TestSiteBuildRunner_WaitsForTheSecondFetch(t *testing.T) {
	runner, client := newBuildRunner(t)
	ctx := context.Background()
	spec := testRunSpec()
	if err := runner.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "site-build-x-abcde", Namespace: "site-builds", Labels: map[string]string{siteBuildComponentKey: siteBuildComponent, siteBuildLabelBuild: spec.BuildID}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, StartTime: &now, InitContainerStatuses: []corev1.ContainerStatus{{Name: siteBuildClone,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"}}}}},
	}
	if _, err := client.clientset.CoreV1().Pods("site-builds").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []sitebuilds.RunPhase{sitebuilds.RunRunning, sitebuilds.RunFailed} {
		failedFetch(t, client, "site-builds", pod.Name, "spec.initContainers{"+siteBuildClone+"}", noLogin, 1)
		if status, err := runner.Status(ctx, spec.BuildID); err != nil || status.Phase != want {
			t.Fatalf("got %+v %v, want %v", status, err, want)
		}
	}
}

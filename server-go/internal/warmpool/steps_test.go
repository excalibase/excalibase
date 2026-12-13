package warmpool

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type stopRecorder struct{ stopped []string }

func (s *stopRecorder) StopReplication(_ context.Context, namespace, _ string) error {
	s.stopped = append(s.stopped, namespace)
	return nil
}

type stepsWorld struct {
	kube  *k8s.MockClient
	pods  *rvPods
	steps *KubeSteps
}

func newStepsWorld(t *testing.T, clusterToken, podToken int64) *stepsWorld {
	t.Helper()
	kube := k8s.NewMockClient()
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": testCluster, "namespace": testNamespace, "labels": map[string]interface{}{k8s.ServerlessLabel: "true"}},
	}}
	if clusterToken > 0 {
		cluster.SetAnnotations(map[string]string{LeaseTokenAnnotation: strconv.FormatInt(clusterToken, 10)})
	}
	kube.CRDs[testNamespace+"/"+testCluster] = cluster
	pods := newRVPods(podToken)
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, kube, pods)
	steps, err := NewKubeSteps(writer, kube, pods, &stopRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	return &stepsWorld{kube: kube, pods: pods, steps: steps}
}

func (w *stepsWorld) annotations() map[string]string {
	return w.kube.CRDs[testNamespace+"/"+testCluster].GetAnnotations()
}

func TestKubeStepsFenceRecordsTheProjectAndTheTokenAndLiftsCleanly(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	at := time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC)
	if err := w.steps.SetFence(context.Background(), testLease(), testDatabase(), true, at); err != nil {
		t.Fatal(err)
	}
	got := w.annotations()
	if got[k8s.FencedInstancesAnnotation] != `["*"]` || got[ProjectAnnotation] != "abc" ||
		got[AsleepSinceAnnotation] != "2026-12-12T01:02:03Z" || got[LeaseTokenAnnotation] != "7" {
		t.Fatalf("annotations %v", got)
	}
	state, err := w.steps.Cluster(context.Background(), testNamespace, testCluster)
	if err != nil || !state.Fenced || state.Hibernated {
		t.Fatalf("state %+v %v", state, err)
	}
	if err := w.steps.SetFence(context.Background(), testLease(), testDatabase(), false, at); err != nil {
		t.Fatal(err)
	}
	got = w.annotations()
	if _, fenced := got[k8s.FencedInstancesAnnotation]; fenced || got[AsleepSinceAnnotation] != "" {
		t.Fatalf("annotations after the wake %v", got)
	}
}

// Every write the pool makes carries the lease: a later holder's token on the
// object refuses it, whichever step it is.
func TestKubeStepsRefuseEveryWriteFromAStaleHolder(t *testing.T) {
	ctx := context.Background()
	writes := map[string]func(*KubeSteps) error{
		"fence":       func(s *KubeSteps) error { return s.SetFence(ctx, testLease(), testDatabase(), true, time.Now()) },
		"unfence":     func(s *KubeSteps) error { return s.SetFence(ctx, testLease(), testDatabase(), false, time.Now()) },
		"hibernate":   func(s *KubeSteps) error { return s.SetHibernation(ctx, testLease(), testCluster, true) },
		"unhibernate": func(s *KubeSteps) error { return s.SetHibernation(ctx, testLease(), testCluster, false) },
		"resize":      func(s *KubeSteps) error { return s.Resize(ctx, testLease(), testPod, warmSize) },
		"stamp":       func(s *KubeSteps) error { return s.StampPod(ctx, testLease(), testPod) },
	}
	later := testLease().Token + 1
	for name, write := range writes {
		w := newStepsWorld(t, later, later)
		if err := write(w.steps); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
			t.Errorf("%s: got %v", name, err)
		}
		if _, fenced := w.annotations()[k8s.FencedInstancesAnnotation]; fenced || w.annotations()[hibernationAnnotation] != "" {
			t.Errorf("%s: the cluster changed: %v", name, w.annotations())
		}
		if w.pods.updates+w.pods.resizes != 0 {
			t.Errorf("%s: the pod changed", name)
		}
	}
}

func TestKubeStepsHibernationFlipsTheAnnotation(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	if err := w.steps.SetHibernation(context.Background(), testLease(), testCluster, true); err != nil {
		t.Fatal(err)
	}
	if w.annotations()[hibernationAnnotation] != "on" {
		t.Fatalf("annotations %v", w.annotations())
	}
	if err := w.steps.SetHibernation(context.Background(), testLease(), testCluster, false); err != nil {
		t.Fatal(err)
	}
	if w.annotations()[hibernationAnnotation] != "off" {
		t.Fatalf("annotations %v", w.annotations())
	}
}

func TestKubeStepsReadsWhatTheKubeletApplied(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	w.pods.pod.Spec.NodeName = testNode
	w.pods.pod.Status = corev1.PodStatus{
		Phase:      corev1.PodRunning,
		Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "postgres", Resources: func() *corev1.ResourceRequirements {
			applied := sizedResources(warmSize)
			return &applied
		}()}},
	}
	state, err := w.steps.Pod(context.Background(), testNamespace, testPod)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Running || state.Ready || state.Node != testNode || !state.Holds(warmSize) || state.Holds(soldSize) {
		t.Fatalf("state %+v", state)
	}
	w.pods.pod.Status.Conditions = append(w.pods.pod.Status.Conditions,
		corev1.PodCondition{Type: corev1.PodResizePending, Status: corev1.ConditionTrue, Reason: corev1.PodReasonInfeasible})
	state, _ = w.steps.Pod(context.Background(), testNamespace, testPod)
	if state.Holds(warmSize) || !state.Infeasible {
		t.Fatalf("a pending resize reads settled: %+v", state)
	}
	w.pods.pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodResizeInProgress, Status: corev1.ConditionTrue}}
	if state, _ = w.steps.Pod(context.Background(), testNamespace, testPod); state.Holds(warmSize) {
		t.Fatalf("a resize in progress reads settled: %+v", state)
	}
}

type missingPods struct{ rvPods }

func (missingPods) GetPod(context.Context, string, string) (*corev1.Pod, error) {
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, testPod)
}

func TestKubeStepsAMissingPodIsNotAnError(t *testing.T) {
	kube := k8s.NewMockClient()
	writer := newTestWriter(t, &budgetGuard{budget: time.Second}, kube, &missingPods{})
	steps, err := NewKubeSteps(writer, kube, &missingPods{}, &stopRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := steps.Pod(context.Background(), testNamespace, testPod)
	if err != nil || state.Exists {
		t.Fatalf("state %+v %v", state, err)
	}
}

func TestKubeStepsAsksThePodWhetherPostgresStopped(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	for answer, want := range map[string]bool{"stopped\n": true, "running\n": false} {
		w.kube.ExecAnswer = func([]string) (string, error) { return answer, nil }
		if stopped, err := w.steps.PostgresStopped(context.Background(), testNamespace, testPod); err != nil || stopped != want {
			t.Errorf("%q: %v %v", answer, stopped, err)
		}
	}
	w.kube.ExecAnswer = func([]string) (string, error) { return "maybe", nil }
	if _, err := w.steps.PostgresStopped(context.Background(), testNamespace, testPod); err == nil {
		t.Error("an unexpected answer read as an answer")
	}
	w.kube.ExecAnswer = func([]string) (string, error) { return "", errors.New("exec refused") }
	if _, err := w.steps.PostgresStopped(context.Background(), testNamespace, testPod); err == nil {
		t.Error("a failed probe read as an answer")
	}
}

func TestKubeStepsStopsReplicationAndSuspendsBackups(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	if err := w.steps.StopReplication(context.Background(), testNamespace, "abc"); err != nil {
		t.Fatal(err)
	}
	if got := w.steps.replication.(*stopRecorder).stopped; len(got) != 1 || got[0] != testNamespace {
		t.Fatalf("stopped %v", got)
	}
	if err := w.steps.SetBackupsSuspended(context.Background(), testNamespace, "abc", true); err != nil {
		t.Fatal(err)
	}
}

func TestNewKubeStepsNeedsItsParts(t *testing.T) {
	if _, err := NewKubeSteps(nil, k8s.NewMockClient(), newRVPods(0), &stopRecorder{}); err == nil {
		t.Error("no writer accepted")
	}
}

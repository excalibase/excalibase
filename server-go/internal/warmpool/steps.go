package warmpool

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Annotations the pool keeps on a sleeping database's Cluster. The sleeper
// source reads them back: which project it is and since when it sleeps.
const (
	ProjectAnnotation     = "excalibase.io/warm-project"
	AsleepSinceAnnotation = "excalibase.io/asleep-since"
	// fenceAll is CNPG's fence on every instance of the Cluster: a replica of a
	// sleeping primary must not be promoted while it sleeps.
	fenceAll = `["*"]`
)

// postmasterProbe prints whether Postgres still holds its data directory. A clean
// stop removes postmaster.pid, so its absence means the fence has taken effect.
const postmasterProbe = `if [ -e "${PGDATA:-/var/lib/postgresql/data/pgdata}/postmaster.pid" ]; then echo running; else echo stopped; fi`

// ClusterState is what the pool reads of a Cluster.
type ClusterState struct {
	Fenced     bool
	Hibernated bool
}

// PodState is what the pool reads of a database's instance pod. Allocated is
// the size the kubelet applied (status.containerStatuses[].resources), not the
// size the spec asks for.
type PodState struct {
	Exists     bool
	Running    bool
	Ready      bool
	Node       string
	Allocated  Size
	Requested  Size
	Settled    bool
	Infeasible bool
}

// Holds reports whether the kubelet has applied size to the pod, requests and
// limits both, with no resize still pending or in progress.
func (s PodState) Holds(size Size) bool {
	return s.Exists && s.Settled && s.Allocated == size && s.Requested == size
}

// Steps is every Kubernetes action the pool takes. Each write takes the disk's
// lease and goes through the Writer, so Kubernetes refuses it from a stale holder.
type Steps interface {
	Cluster(ctx context.Context, namespace, cluster string) (ClusterState, error)
	SetFence(ctx context.Context, lease Lease, db Database, on bool, at time.Time) error
	SetHibernation(ctx context.Context, lease Lease, cluster string, on bool) error
	Resize(ctx context.Context, lease Lease, pod string, size Size) error
	StampPod(ctx context.Context, lease Lease, pod string) error
	Pod(ctx context.Context, namespace, pod string) (PodState, error)
	// PodChanges signals each change of the pod until stop is called. A closed
	// or nil channel tells nothing: the caller polls as well.
	PodChanges(ctx context.Context, namespace, pod string) (changes <-chan struct{}, stop func())
	PostgresStopped(ctx context.Context, namespace, pod string) (bool, error)
	SetBackupsSuspended(ctx context.Context, namespace, projectID string, suspended bool) error
	StopReplication(ctx context.Context, namespace, projectID string) error
}

// Replication stops a project's CDC watchers before its Postgres stops (EXC-363).
type Replication interface {
	StopReplication(ctx context.Context, namespace, projectID string) error
}

// KubeSteps is Steps over the Kubernetes API.
type KubeSteps struct {
	writer      *Writer
	kube        k8s.KubeClient
	pods        PodAPI
	replication Replication
}

var _ Steps = (*KubeSteps)(nil)

// NewKubeSteps returns the pool's Kubernetes steps.
func NewKubeSteps(writer *Writer, kube k8s.KubeClient, pods PodAPI, replication Replication) (*KubeSteps, error) {
	if writer == nil || kube == nil || pods == nil || replication == nil {
		return nil, errors.New("warmpool: the steps need a writer, a Kubernetes client, a pod API and replication")
	}
	return &KubeSteps{writer: writer, kube: kube, pods: pods, replication: replication}, nil
}

// Cluster reads whether the Cluster is fenced and hibernated.
func (k *KubeSteps) Cluster(ctx context.Context, namespace, cluster string) (ClusterState, error) {
	obj, err := k.kube.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster)
	if err != nil {
		return ClusterState{}, fmt.Errorf(readClusterError, cluster, err)
	}
	return ClusterState{Fenced: k8s.ClusterFenced(obj), Hibernated: obj.GetAnnotations()[hibernationAnnotation] == "on"}, nil
}

// SetFence fences every instance and records the project and when it slept, or
// lifts the fence and the sleep time.
func (k *KubeSteps) SetFence(ctx context.Context, lease Lease, db Database, on bool, at time.Time) error {
	return k.writer.UpdateCluster(ctx, lease, db.Cluster, func(cluster *unstructured.Unstructured) error {
		// Read fresh under the lease: a database made always-on since the pass listed it is not fenced.
		if on && cluster.GetLabels()[k8s.ServerlessLabel] != "true" {
			return fmt.Errorf("%w: %s", ErrNotServerless, db.ProjectID)
		}
		annotations := copyAnnotations(cluster)
		if on {
			annotations[k8s.FencedInstancesAnnotation] = fenceAll
			annotations[ProjectAnnotation] = db.ProjectID
			annotations[AsleepSinceAnnotation] = at.UTC().Format(time.RFC3339)
		} else {
			delete(annotations, k8s.FencedInstancesAnnotation)
			delete(annotations, AsleepSinceAnnotation)
		}
		cluster.SetAnnotations(annotations)
		return nil
	})
}

// SetHibernation turns CNPG hibernation on (the pod goes, the disk stays) or off.
func (k *KubeSteps) SetHibernation(ctx context.Context, lease Lease, cluster string, on bool) error {
	value := "off"
	if on {
		value = "on"
	}
	return k.writer.UpdateCluster(ctx, lease, cluster, func(obj *unstructured.Unstructured) error {
		annotations := copyAnnotations(obj)
		annotations[hibernationAnnotation] = value
		obj.SetAnnotations(annotations)
		return nil
	})
}

// Resize sets the pod's database container to size in place.
func (k *KubeSteps) Resize(ctx context.Context, lease Lease, pod string, size Size) error {
	_, err := k.writer.ResizePod(ctx, lease, pod, size)
	return err
}

// StampPod puts the lease's token on the pod.
func (k *KubeSteps) StampPod(ctx context.Context, lease Lease, pod string) error {
	_, err := k.writer.StampPod(ctx, lease, pod)
	return err
}

// Pod reads the instance pod; a pod that does not exist is not an error.
func (k *KubeSteps) Pod(ctx context.Context, namespace, name string) (PodState, error) {
	pod, err := k.pods.GetPod(ctx, namespace, name)
	if apierrors.IsNotFound(err) {
		return PodState{}, nil
	}
	if err != nil {
		return PodState{}, fmt.Errorf("read pod %s: %w", name, err)
	}
	return podStateOf(pod), nil
}

// PostgresStopped asks the pod whether Postgres still holds its data directory.
func (k *KubeSteps) PostgresStopped(ctx context.Context, namespace, pod string) (bool, error) {
	out, err := k.kube.ExecInPod(ctx, namespace, pod, postgresContainer, []string{"sh", "-c", postmasterProbe})
	if err != nil {
		return false, fmt.Errorf("probe postgres in %s: %w", pod, err)
	}
	switch strings.TrimSpace(out) {
	case "stopped":
		return true, nil
	case "running":
		return false, nil
	}
	return false, fmt.Errorf("probe postgres in %s: unexpected answer %q", pod, strings.TrimSpace(out))
}

// SetBackupsSuspended suspends or resumes the project's nightly backup.
func (k *KubeSteps) SetBackupsSuspended(ctx context.Context, namespace, projectID string, suspended bool) error {
	return k8s.SetScheduledBackupSuspended(ctx, k.kube, namespace, projectID, suspended)
}

// StopReplication removes the project's watchers.
func (k *KubeSteps) StopReplication(ctx context.Context, namespace, projectID string) error {
	return k.replication.StopReplication(ctx, namespace, projectID)
}

func copyAnnotations(obj *unstructured.Unstructured) map[string]string {
	annotations := map[string]string{}
	for key, value := range obj.GetAnnotations() {
		annotations[key] = value
	}
	return annotations
}

func podStateOf(pod *corev1.Pod) PodState {
	state := PodState{
		Exists:  true,
		Running: pod.Status.Phase == corev1.PodRunning && pod.DeletionTimestamp == nil,
		Node:    pod.Spec.NodeName,
		// The kubelet's sizes are of the spec it last read (EXC-1164).
		Settled: pod.Status.ObservedGeneration >= pod.Generation,
	}
	for _, condition := range pod.Status.Conditions {
		switch condition.Type {
		case corev1.PodReady:
			state.Ready = condition.Status == corev1.ConditionTrue
		case corev1.PodResizePending:
			state.Settled = false
			state.Infeasible = condition.Reason == corev1.PodReasonInfeasible
		case corev1.PodResizeInProgress:
			state.Settled = false
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == postgresContainer && status.Resources != nil {
			state.Allocated = sizeOf(status.Resources.Limits)
			state.Requested = sizeOf(status.Resources.Requests)
		}
	}
	return state
}

func sizeOf(list corev1.ResourceList) Size {
	return Size{CPUMilli: list.Cpu().MilliValue(), MemBytes: list.Memory().Value()}
}

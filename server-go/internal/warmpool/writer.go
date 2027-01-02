package warmpool

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// LeaseTokenAnnotation carries the token of the last lease that wrote the object.
// It is what makes the lease a fencing token: Kubernetes itself refuses a write
// from a holder whose token is lower (review of PR 1001).
const LeaseTokenAnnotation = "excalibase.io/warm-lease-token"

// postgresContainer is the CNPG instance pod's database container.
const postgresContainer = "postgres"

// readClusterError wraps a failed read of a Cluster.
const readClusterError = "read cluster %s: %w"

// clusterLabel names the Cluster a CNPG instance pod belongs to.
const clusterLabel = "cnpg.io/cluster"

// writeAttempts bounds the retries on an ordinary conflict, the operator writing
// status between our read and our write.
const writeAttempts = 5

// Size is a pod's CPU and memory; requests and limits are set equal, so a
// Guaranteed CNPG pod stays Guaranteed through an in-place resize.
type Size struct {
	CPUMilli int64
	MemBytes int64
}

// ClusterAPI reads and writes CNPG Clusters. UpdateCRD must send the object's
// resourceVersion, which the API server checks (k8s.KubeClient does).
type ClusterAPI interface {
	GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error)
	UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error
}

// PodAPI lists and reads pods, updates them and resizes them in place, each
// write checked against the resourceVersion it carries.
type PodAPI interface {
	ListPods(ctx context.Context, namespace, labelSelector string) ([]corev1.Pod, error)
	GetPod(ctx context.Context, namespace, name string) (*corev1.Pod, error)
	WatchPod(ctx context.Context, namespace, name string) (watch.Interface, error)
	UpdatePod(ctx context.Context, namespace string, pod *corev1.Pod) (*corev1.Pod, error)
	ResizePod(ctx context.Context, namespace string, pod *corev1.Pod) (*corev1.Pod, error)
}

// Writer is the only way the warm pool writes to a database's Cluster or pod.
// Each write reads the object, refuses it when a later lease's token is stamped
// on it, stamps its own token in the same update, and sends the resourceVersion
// it read. A holder that stalled past its lease therefore loses: either it reads
// the later token, or its write conflicts and the re-read does. Each write is
// also sent only within the lease's time left (Fence.Guard); that keeps a stale
// write rare, and the token refuses the rest.
type Writer struct {
	guard    LeaseGuard
	clusters ClusterAPI
	pods     PodAPI
}

// NewWriter returns the token-guarded writer.
func NewWriter(guard LeaseGuard, clusters ClusterAPI, pods PodAPI) (*Writer, error) {
	if guard == nil || clusters == nil || pods == nil {
		return nil, errors.New("warmpool: a writer needs a lease guard, a cluster API and a pod API")
	}
	return &Writer{guard: guard, clusters: clusters, pods: pods}, nil
}

// UpdateCluster applies mutate to the Cluster under lease.
//
// The Cluster is claimed, then each of its pods is stamped, and only then is the
// change written. A stale holder that checked the Cluster before our claim
// still has to write a pod it read before our stamp, so its write conflicts and
// its re-read sees our token; a pod created after our claim meets our token on
// the Cluster. So once a Cluster change lands, no stale pod write can (review of
// PR 1001, round 3). A failed claim or stamp leaves the Cluster unchanged.
func (w *Writer) UpdateCluster(ctx context.Context, lease Lease, cluster string, mutate func(*unstructured.Unstructured) error) error {
	if err := w.write(ctx, lease, func(ctx context.Context) error { return w.claimCluster(ctx, lease, cluster) }); err != nil {
		return err
	}
	if err := w.stampClusterPods(ctx, lease, cluster); err != nil {
		return err
	}
	return w.write(ctx, lease, func(ctx context.Context) error {
		obj, err := w.clusters.GetCRD(ctx, k8s.CNPGClusterGVR, lease.Disk.Namespace, cluster)
		if err != nil {
			return fmt.Errorf(readClusterError, cluster, err)
		}
		if err := checkToken(obj.GetAnnotations(), lease); err != nil {
			return err
		}
		if err := mutate(obj); err != nil {
			return err
		}
		obj.SetAnnotations(withToken(obj.GetAnnotations(), lease))
		return w.clusters.UpdateCRD(ctx, k8s.CNPGClusterGVR, lease.Disk.Namespace, obj)
	})
}

// stampClusterPods stamps lease's token on every pod of the Cluster. A pod
// deleted since the list has nothing left to protect.
func (w *Writer) stampClusterPods(ctx context.Context, lease Lease, cluster string) error {
	pods, err := w.pods.ListPods(ctx, lease.Disk.Namespace, clusterLabel+"="+cluster)
	if err != nil {
		return fmt.Errorf("list the pods of cluster %s: %w", cluster, err)
	}
	for i := range pods {
		if _, err := w.StampPod(ctx, lease, pods[i].Name); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// StampPod puts the lease's token on the pod. A wake stamps the pod before it
// lifts the fence, so a stale holder's later resize of that pod is refused.
func (w *Writer) StampPod(ctx context.Context, lease Lease, pod string) (*corev1.Pod, error) {
	var written *corev1.Pod
	err := w.write(ctx, lease, func(ctx context.Context) error {
		var err error
		written, err = w.stampPod(ctx, lease, pod)
		return err
	})
	return written, err
}

// ResizePod sets the database container to size in place, after stamping the pod.
func (w *Writer) ResizePod(ctx context.Context, lease Lease, pod string, size Size) (*corev1.Pod, error) {
	var written *corev1.Pod
	err := w.write(ctx, lease, func(ctx context.Context) error {
		current, err := w.stampPod(ctx, lease, pod)
		if err != nil {
			return err
		}
		if err := setContainerSize(current, size); err != nil {
			return err
		}
		written, err = w.pods.ResizePod(ctx, lease.Disk.Namespace, current)
		if err != nil {
			return fmt.Errorf("resize %s: %w", pod, err)
		}
		return nil
	})
	return written, err
}

// stampPod returns the pod carrying lease's token, writing the stamp when it is not there yet.
//
// CNPG recreates the pod without our annotation, so the pod's own token is not
// enough: the pod's Cluster must carry ours as well, and is claimed (stamped)
// first when it does not. Every holder therefore writes the Cluster before its
// first pod write, and a stale holder meets the later token on the Cluster even
// on a pod nobody has stamped yet (review of PR 1001). The pod is read before the
// Cluster and written with the resourceVersion read then: a later holder's pod
// write in between, its own or the stamp every Cluster change makes first,
// makes ours conflict, and the re-read sees its token.
func (w *Writer) stampPod(ctx context.Context, lease Lease, name string) (*corev1.Pod, error) {
	pod, err := w.pods.GetPod(ctx, lease.Disk.Namespace, name)
	if err != nil {
		return nil, fmt.Errorf("read pod %s: %w", name, err)
	}
	if err := checkToken(pod.Annotations, lease); err != nil {
		return nil, err
	}
	cluster := pod.Labels[clusterLabel]
	if cluster == "" {
		return nil, fmt.Errorf("warmpool: pod %s names no cluster, so its lease cannot be checked", name)
	}
	if err := w.claimCluster(ctx, lease, cluster); err != nil {
		return nil, err
	}
	if pod.Annotations[LeaseTokenAnnotation] == strconv.FormatInt(lease.Token, 10) {
		return pod, nil
	}
	pod.Annotations = withToken(pod.Annotations, lease)
	written, err := w.pods.UpdatePod(ctx, lease.Disk.Namespace, pod)
	if err != nil {
		return nil, fmt.Errorf("stamp pod %s: %w", name, err)
	}
	return written, nil
}

// claimCluster puts lease's token on the Cluster unless it is there already,
// refusing a Cluster a later lease wrote.
func (w *Writer) claimCluster(ctx context.Context, lease Lease, name string) error {
	obj, err := w.clusters.GetCRD(ctx, k8s.CNPGClusterGVR, lease.Disk.Namespace, name)
	if err != nil {
		return fmt.Errorf(readClusterError, name, err)
	}
	if err := checkToken(obj.GetAnnotations(), lease); err != nil {
		return err
	}
	if obj.GetAnnotations()[LeaseTokenAnnotation] == strconv.FormatInt(lease.Token, 10) {
		return nil
	}
	obj.SetAnnotations(withToken(obj.GetAnnotations(), lease))
	if err := w.clusters.UpdateCRD(ctx, k8s.CNPGClusterGVR, lease.Disk.Namespace, obj); err != nil {
		return fmt.Errorf("claim cluster %s: %w", name, err)
	}
	return nil
}

// write runs one guarded write, again on an ordinary conflict, each time bounded
// by the lease's time left as the guard measures it.
func (w *Writer) write(ctx context.Context, lease Lease, attempt func(context.Context) error) error {
	var err error
	for range writeAttempts {
		budget, guardErr := w.guard.Guard(ctx, lease)
		if guardErr != nil {
			return guardErr
		}
		if err = bounded(ctx, budget, attempt); !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("warmpool: %s kept changing under the write: %w", lease.Disk.Key(), err)
}

func bounded(ctx context.Context, budget time.Duration, attempt func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return attempt(ctx)
}

// checkToken returns ErrWarmDiskLeaseLost when a later lease already wrote the object.
func checkToken(annotations map[string]string, lease Lease) error {
	raw, ok := annotations[LeaseTokenAnnotation]
	if !ok {
		return nil
	}
	stored, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fmt.Errorf("warmpool: unreadable %s %q on %s", LeaseTokenAnnotation, raw, lease.Disk.Key())
	}
	if stored > lease.Token {
		return fmt.Errorf("write %s: token %d after ours %d: %w", lease.Disk.Key(), stored, lease.Token, storage.ErrWarmDiskLeaseLost)
	}
	return nil
}

// withToken is a copy of annotations carrying lease's token.
func withToken(annotations map[string]string, lease Lease) map[string]string {
	out := make(map[string]string, len(annotations)+1)
	maps.Copy(out, annotations)
	out[LeaseTokenAnnotation] = strconv.FormatInt(lease.Token, 10)
	return out
}

func setContainerSize(pod *corev1.Pod, size Size) error {
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == postgresContainer {
			pod.Spec.Containers[i].Resources = sizedResources(size)
			return nil
		}
	}
	return fmt.Errorf("warmpool: pod %s has no %s container", pod.Name, postgresContainer)
}

func sizedResources(size Size) corev1.ResourceRequirements {
	list := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewMilliQuantity(size.CPUMilli, resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(size.MemBytes, resource.BinarySI),
	}
	return corev1.ResourceRequirements{Requests: list, Limits: list.DeepCopy()}
}

// KubePods is PodAPI over a clientset.
type KubePods struct{ client kubernetes.Interface }

var _ PodAPI = KubePods{}

// NewKubePods returns PodAPI over client.
func NewKubePods(client kubernetes.Interface) KubePods { return KubePods{client: client} }

// ListPods lists the pods labelSelector matches.
func (k KubePods) ListPods(ctx context.Context, namespace, labelSelector string) ([]corev1.Pod, error) {
	list, err := k.client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// GetPod reads a pod.
func (k KubePods) GetPod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return k.client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

// UpdatePod writes a pod; its resourceVersion is the precondition.
func (k KubePods) UpdatePod(ctx context.Context, namespace string, pod *corev1.Pod) (*corev1.Pod, error) {
	return k.client.CoreV1().Pods(namespace).Update(ctx, pod, metav1.UpdateOptions{})
}

// ResizePod writes the pod's resources through the resize subresource.
func (k KubePods) ResizePod(ctx context.Context, namespace string, pod *corev1.Pod) (*corev1.Pod, error) {
	return k.client.CoreV1().Pods(namespace).UpdateResize(ctx, pod.Name, pod, metav1.UpdateOptions{})
}

package warmpool

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// nodePinKeys are the volume node-affinity keys that name one server: OpenEBS
// LVM LocalPV (prod tenant storage) and the generic hostname pin.
var nodePinKeys = map[string]bool{"openebs.io/nodename": true, "kubernetes.io/hostname": true}

// KubeDiskInspector reads disks from the Kubernetes API.
type KubeDiskInspector struct {
	client kubernetes.Interface
}

var _ DiskInspector = (*KubeDiskInspector)(nil)

// NewKubeDiskInspector returns a DiskInspector over client.
func NewKubeDiskInspector(client kubernetes.Interface) *KubeDiskInspector {
	return &KubeDiskInspector{client: client}
}

// DiskNode follows the claim to its volume and reads the one server the volume
// is pinned to. Anything else (unbound, unpinned, pinned to several) is ErrNotLocal:
// guessing a server would wake the database where its data is not.
func (k *KubeDiskInspector) DiskNode(ctx context.Context, disk DiskID) (string, error) {
	claim, err := k.client.CoreV1().PersistentVolumeClaims(disk.Namespace).Get(ctx, disk.PVC, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read claim %s: %w", disk.Key(), err)
	}
	if claim.Spec.VolumeName == "" {
		return "", fmt.Errorf("%w: %s is not bound", ErrNotLocal, disk.Key())
	}
	volume, err := k.client.CoreV1().PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read volume of %s: %w", disk.Key(), err)
	}
	node := pinnedNode(volume)
	if node == "" {
		return "", fmt.Errorf("%w: volume %s of %s", ErrNotLocal, volume.Name, disk.Key())
	}
	return node, nil
}

// pinnedNode is the single server the volume's affinity names, or "".
func pinnedNode(volume *corev1.PersistentVolume) string {
	if volume.Spec.NodeAffinity == nil || volume.Spec.NodeAffinity.Required == nil {
		return ""
	}
	terms := volume.Spec.NodeAffinity.Required.NodeSelectorTerms
	if len(terms) != 1 {
		return ""
	}
	node := ""
	for _, requirement := range terms[0].MatchExpressions {
		if !nodePinKeys[requirement.Key] {
			continue
		}
		if requirement.Operator != corev1.NodeSelectorOpIn || len(requirement.Values) != 1 {
			return ""
		}
		if node != "" && node != requirement.Values[0] {
			return ""
		}
		node = requirement.Values[0]
	}
	return node
}

// DiskPods lists the pods in the disk's namespace that mount its claim and have
// not finished. A Terminating pod counts: its containers may still have the
// data directory open.
func (k *KubeDiskInspector) DiskPods(ctx context.Context, disk DiskID) ([]string, error) {
	pods, err := k.client.CoreV1().Pods(disk.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", disk.Namespace, err)
	}
	var holders []string
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if mountsClaim(pod, disk.PVC) {
			holders = append(holders, pod.Name)
		}
	}
	return holders, nil
}

func mountsClaim(pod *corev1.Pod, claim string) bool {
	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == claim {
			return true
		}
	}
	return false
}

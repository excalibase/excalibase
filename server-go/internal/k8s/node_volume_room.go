package k8s

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// lvmProvisioner is the OpenEBS LVM LocalPV driver; its classes are the ones whose room is per server.
	lvmProvisioner = "local.csi.openebs.io"
	// selectedNodeAnnotation is the server the scheduler chose for a WaitForFirstConsumer claim.
	selectedNodeAnnotation = "volume.kubernetes.io/selected-node"
)

// NodeVolumeRoom is, per server, the largest volume the storage class can still
// create there, read the way the LVM driver answers the scheduler: the free
// space of the best matching volume group in the node's LVMNode report (plus
// the free space of its thin pool for a thin class), the figure the driver
// publishes as CSIStorageCapacity and the scheduler compares a volume's size
// with. Claims the scheduler already placed on a server but the driver has not
// cut yet are taken off it.
//
// It returns nil, nil when the class is not served by the LVM driver or no LVM
// namespace was given (WithNodeVolumeRoom): there is no per-server report to check against.
func (c *Client) NodeVolumeRoom(ctx context.Context, storageClass string) (map[string]int64, error) {
	return c.nodeVolumeRoom(ctx, storageClass, everyRecorded)
}

func (c *Client) nodeVolumeRoom(ctx context.Context, storageClass string, count recordedDisks) (map[string]int64, error) {
	namespace := c.volumeRoomNamespace
	if namespace == "" || storageClass == "" {
		return nil, nil
	}
	class, err := c.clientset.StorageV1().StorageClasses().Get(ctx, storageClass, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w: read StorageClass %q: %v", ErrStorageCapacityUnknown, storageClass, err)
	}
	if class.Provisioner != lvmProvisioner {
		return nil, nil
	}
	pattern, err := classVolumeGroups(class.Parameters)
	if err != nil {
		return nil, fmt.Errorf("%w: StorageClass %q: %v", ErrStorageCapacityUnknown, storageClass, err)
	}
	nodes, err := c.dynamicClient.Resource(LVMNodeGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w: list LVM nodes: %v", ErrStorageCapacityUnknown, err)
	}
	thinClass := classParam(class.Parameters, "thinprovision") == "yes"
	room, err := lvmRoom(nodes.Items, pattern, thinClass, classParam(class.Parameters, "thinpoolname"))
	if err != nil {
		return nil, err
	}
	claims, err := c.clientset.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w: list volume claims: %v", ErrStorageCapacityUnknown, err)
	}
	takePendingClaims(room, claims.Items, storageClass)
	// A thin pool is overprovisioned by design: what its claims ask for bounds nothing. A thin and a thick
	// class cutting from one volume group would make that wrong; no install has such a pair.
	if thinClass {
		return room, nil
	}
	if err := c.boundByCommitted(ctx, room, nodes.Items, pattern, claims.Items, count); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStorageCapacityUnknown, err)
	}
	return room, nil
}

// takePendingClaims takes off the claims of the class placed on a server whose volume is not made yet.
func takePendingClaims(room map[string]int64, claims []corev1.PersistentVolumeClaim, storageClass string) {
	for i := range claims {
		claim := &claims[i]
		node := claim.Annotations[selectedNodeAnnotation]
		if claim.Status.Phase != corev1.ClaimPending || node == "" ||
			claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName != storageClass {
			continue
		}
		if _, known := room[node]; known {
			room[node] = max(0, room[node]-claim.Spec.Resources.Requests.Storage().Value())
		}
	}
}

// classParam reads a StorageClass parameter the way the driver does: keys in any case, values as written.
func classParam(params map[string]string, key string) string {
	for name, value := range params {
		if strings.EqualFold(name, key) {
			return value
		}
	}
	return ""
}

// classVolumeGroups is the volume groups a class cuts volumes from: volgroup is one name and wins over vgpattern, a regular expression.
func classVolumeGroups(params map[string]string) (*regexp.Regexp, error) {
	pattern := classParam(params, "vgpattern")
	if group := classParam(params, "volgroup"); group != "" {
		pattern = "^" + regexp.QuoteMeta(group) + "$"
	}
	if pattern == "" {
		return nil, fmt.Errorf("it names no volgroup or vgpattern")
	}
	return regexp.Compile(pattern)
}

// lvmRoom is each reporting node's largest free volume size across its matching groups.
func lvmRoom(nodes []unstructured.Unstructured, pattern *regexp.Regexp, thin bool, thinPool string) (map[string]int64, error) {
	room := map[string]int64{}
	for i := range nodes {
		node := &nodes[i]
		groups, _, _ := unstructured.NestedSlice(node.Object, "volumeGroups")
		room[node.GetName()] = 0
		for _, raw := range groups {
			group, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := group["name"].(string)
			if !pattern.MatchString(name) {
				continue
			}
			free, err := quantityBytes(group["free"])
			if err != nil {
				return nil, fmt.Errorf("%w: node %s reports %v free for %s", ErrStorageCapacityUnknown, node.GetName(), group["free"], name)
			}
			if thin {
				free += thinPoolFree(group, name, thinPool)
			}
			room[node.GetName()] = max(room[node.GetName()], free)
		}
	}
	return room, nil
}

// thinPoolFree is the free space of the class's thin pool in a group: the one the class names, else "<group>_thinpool".
func thinPoolFree(group map[string]interface{}, groupName, poolName string) int64 {
	if poolName == "" {
		poolName = groupName + "_thinpool"
	}
	pools, _ := group["thinPools"].([]interface{})
	for _, raw := range pools {
		if pool, ok := raw.(map[string]interface{}); ok && fmt.Sprint(pool["name"]) == poolName {
			free, err := quantityBytes(pool["free"])
			if err != nil {
				return 0
			}
			return free
		}
	}
	return 0
}

func quantityBytes(value interface{}) (int64, error) {
	quantity, err := resource.ParseQuantity(fmt.Sprint(value))
	if err != nil {
		return 0, err
	}
	return quantity.Value(), nil
}

// WithNodeVolumeRoom names the namespace where the LVM driver reports each server's volume room. Without it
// NodeVolumeRoom reports nothing and no per-server check is made: an install on another storage driver.
func (c *Client) WithNodeVolumeRoom(namespace string) *Client {
	configured := *c
	configured.volumeRoomNamespace = namespace
	return &configured
}

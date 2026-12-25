package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The platform holds a database whose disk is nearly full read-only (EXC-1046). The setting is a
// cluster parameter, which CloudNativePG reloads without a restart and which reaches open sessions.
// It is only a default: a session can switch it off to delete data.
const (
	readOnlyParameter      = "default_transaction_read_only"
	tempFileLimitParameter = "temp_file_limit"
	diskReadOnlyAnnotation = "excalibase.io/disk-read-only"
)

// DiskReadOnly is why and since when the platform holds a cluster read-only.
type DiskReadOnly struct {
	// Room says the volume ran out of room while the data was within the plan or its line (EXC-1260).
	Room  bool      `json:"room,omitempty"`
	Since time.Time `json:"since"`
	// Uploads says the disk filled with backup files that could not be uploaded, which is not the customer's doing.
	Uploads bool `json:"uploads,omitempty"`
	// WritersEnded says the transactions that were still writing have been ended.
	WritersEnded bool `json:"writersEnded,omitempty"`
}

// ReadDiskReadOnly is the platform's hold on the cluster; false when it holds none.
func ReadDiskReadOnly(cluster *unstructured.Unstructured) (DiskReadOnly, bool) {
	raw := cluster.GetAnnotations()[diskReadOnlyAnnotation]
	if raw == "" {
		return DiskReadOnly{}, false
	}
	var state DiskReadOnly
	// A note that cannot be read is still a hold: it is lifted by the same rule, from no known time.
	_ = json.Unmarshal([]byte(raw), &state)
	return state, true
}

// WithDiskReadOnly is a copy of the cluster held read-only, noted as state.
func WithDiskReadOnly(cluster *unstructured.Unstructured, state DiskReadOnly) *unstructured.Unstructured {
	changed := withParameter(cluster, readOnlyParameter, "on")
	raw, _ := json.Marshal(state)
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[diskReadOnlyAnnotation] = string(raw)
	changed.SetAnnotations(annotations)
	return changed
}

// WithoutDiskReadOnly is a copy of the cluster that takes writes again.
func WithoutDiskReadOnly(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := withParameter(cluster, readOnlyParameter, "")
	annotations := changed.GetAnnotations()
	delete(annotations, diskReadOnlyAnnotation)
	changed.SetAnnotations(annotations)
	return changed
}

// WithTempFileLimit is a copy of the cluster whose sessions may each write at most limit of temporary
// files, and whether that differs from what it has. An empty limit removes the setting.
func WithTempFileLimit(cluster *unstructured.Unstructured, limit string) (*unstructured.Unstructured, bool) {
	spec, _, _ := unstructured.NestedMap(cluster.Object, "spec")
	current, present := postgresParameters(spec)[tempFileLimitParameter].(string)
	if current == limit && (present || limit == "") {
		return cluster, false
	}
	return withParameter(cluster, tempFileLimitParameter, limit), true
}

func withParameter(cluster *unstructured.Unstructured, name, value string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	params := postgresParameters(spec)
	if value == "" {
		delete(params, name)
	} else {
		params[name] = value
	}
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed
}

// ClusterNotEnoughDisk is CloudNativePG's phase for a cluster it will not start because the disk is full.
const ClusterNotEnoughDisk = "Not enough disk space"

const (
	phaseField        = "phase"
	listVolumesFormat = "list the database's volumes: %w"
)

// ClusterDiskFull says the operator holds the cluster down for want of disk room. It does not grow the
// claims of such a cluster (cloudnative-pg#11341), so the platform has to.
func ClusterDiskFull(cluster *unstructured.Unstructured) bool {
	phase, _, _ := unstructured.NestedString(cluster.Object, statusField, phaseField)
	return phase == ClusterNotEnoughDisk
}

// GrowClusterVolumes asks for size on every claim of the cluster that asks for less.
func (c *Client) GrowClusterVolumes(ctx context.Context, namespace, clusterName, size string) error {
	want, err := resource.ParseQuantity(size)
	if err != nil {
		return fmt.Errorf("disk %q: %w", size, err)
	}
	api := c.clientset.CoreV1().PersistentVolumeClaims(namespace)
	claims, err := api.List(ctx, metav1.ListOptions{LabelSelector: clusterVolumeSelector(clusterName)})
	if err != nil {
		return fmt.Errorf(listVolumesFormat, err)
	}
	if len(claims.Items) == 0 {
		return fmt.Errorf("no volumes found for %s", clusterName)
	}
	patch := []byte(fmt.Sprintf(`{"spec":{"resources":{"requests":{"storage":%q}}}}`, want.String()))
	for _, claim := range claims.Items {
		have := claim.Spec.Resources.Requests[corev1.ResourceStorage]
		if have.Cmp(want) >= 0 {
			continue
		}
		if _, err := api.Patch(ctx, claim.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("grow volume %s: %w", claim.Name, err)
		}
	}
	return nil
}
